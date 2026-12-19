// Package nats connects EventForge to NATS JetStream. The stream only carries
// notifications; losing it entirely loses no accepted event, because the
// scheduler re-sends notifications for deliveries that stay queued.
package nats

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// Topology names. Tests override them to isolate parallel runs.
const (
	DefaultStream   = "EVENTFORGE"
	DefaultSubject  = "eventforge.delivery.ready"
	DefaultConsumer = "eventforge-workers"

	// DedupWindow bounds JetStream's Nats-Msg-Id de-duplication. It saves work
	// after an ambiguous publish; correctness never depends on it.
	DedupWindow = 2 * time.Minute

	headerTraceparent = "traceparent"
)

// Options configures a connection.
type Options struct {
	URL, User, Password string
	Stream              string
	Subject             string
	Consumer            string
	MaxAckPending       int
	AckWait             time.Duration
	MaxBytes            int64
	Name                string
}

// Broker is a JetStream connection that survives broker restarts.
type Broker struct {
	opts Options
	conn *natsgo.Conn
	js   jetstream.JetStream
	log  *slog.Logger
}

// Connect returns immediately even when the broker is down; the client keeps
// reconnecting in the background for the lifetime of the process.
func Connect(o Options, log *slog.Logger) (*Broker, error) {
	if o.Stream == "" {
		o.Stream, o.Subject, o.Consumer = DefaultStream, DefaultSubject, DefaultConsumer
	}
	conn, err := natsgo.Connect(o.URL,
		natsgo.Name(o.Name),
		natsgo.UserInfo(o.User, o.Password),
		natsgo.RetryOnFailedConnect(true),
		natsgo.MaxReconnects(-1),
		natsgo.ReconnectWait(time.Second),
		// Fail publishes while disconnected instead of buffering them: the
		// outbox is the durable buffer.
		natsgo.ReconnectBufSize(-1),
		natsgo.DisconnectErrHandler(func(_ *natsgo.Conn, err error) {
			if err != nil {
				log.Warn("broker disconnected", "error", err)
			}
		}),
		natsgo.ReconnectHandler(func(*natsgo.Conn) { log.Info("broker reconnected") }),
	)
	if err != nil {
		return nil, fmt.Errorf("connect to broker: %w", err)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		conn.Close()
		return nil, err
	}
	return &Broker{opts: o, conn: conn, js: js, log: log}, nil
}

// Close drops the connection.
func (b *Broker) Close() { b.conn.Close() }

// Check implements a readiness probe.
func (b *Broker) Check(context.Context) error {
	if !b.conn.IsConnected() {
		return errors.New("broker is not connected")
	}
	return nil
}

// EnsureStream creates or updates the stream. It is idempotent.
func (b *Broker) EnsureStream(ctx context.Context) error {
	_, err := b.js.CreateOrUpdateStream(ctx, jetstream.StreamConfig{
		Name:        b.opts.Stream,
		Description: "Delivery notifications; PostgreSQL is authoritative",
		Subjects:    []string{b.opts.Subject},
		Storage:     jetstream.FileStorage,
		Retention:   jetstream.WorkQueuePolicy,
		// A full stream must refuse new messages so that they stay in the
		// outbox, rather than silently dropping the oldest ones.
		Discard:    jetstream.DiscardNew,
		MaxBytes:   b.opts.MaxBytes,
		Duplicates: DedupWindow,
		Replicas:   1,
	})
	return err
}

// EnsureConsumer creates or updates the shared durable pull consumer.
func (b *Broker) EnsureConsumer(ctx context.Context) (jetstream.Consumer, error) {
	if err := b.EnsureStream(ctx); err != nil {
		return nil, err
	}
	return b.js.CreateOrUpdateConsumer(ctx, b.opts.Stream, jetstream.ConsumerConfig{
		Durable:       b.opts.Consumer,
		Description:   "Shared by every worker replica",
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       b.opts.AckWait,
		MaxAckPending: b.opts.MaxAckPending,
		// Attempts are budgeted in PostgreSQL. A notification is only dropped
		// once the database confirms it has nothing left to do.
		MaxDeliver: -1,
	})
}

// Message is an outbox row ready for publication.
type Message struct {
	ID          string
	Payload     []byte
	Traceparent string
}

// Ack is the broker's confirmation of one message, or its failure.
type Ack struct {
	Sequence uint64
	Err      error
}

// PublishBatch publishes messages concurrently and waits for every explicit
// PubAck. The result has one entry per message, in order.
func (b *Broker) PublishBatch(ctx context.Context, msgs []Message) []Ack {
	out := make([]Ack, len(msgs))
	futures := make([]jetstream.PubAckFuture, len(msgs))
	for i, m := range msgs {
		msg := natsgo.NewMsg(b.opts.Subject)
		msg.Data = m.Payload
		if m.Traceparent != "" {
			msg.Header.Set(headerTraceparent, m.Traceparent)
		}
		futures[i], out[i].Err = b.js.PublishMsgAsync(msg, jetstream.WithMsgID(m.ID), jetstream.WithExpectStream(b.opts.Stream))
	}
	for i, f := range futures {
		if f == nil {
			continue
		}
		select {
		case ack := <-f.Ok():
			out[i].Sequence = ack.Sequence
		case err := <-f.Err():
			out[i].Err = err
		case <-ctx.Done():
			out[i].Err = ctx.Err()
		}
	}
	return out
}

// Traceparent reads the propagated trace context of a message.
func Traceparent(m jetstream.Msg) string { return m.Headers().Get(headerTraceparent) }

// IsMissingTopology reports errors meaning the stream or consumer vanished, for
// example because the broker volume was replaced.
func IsMissingTopology(err error) bool {
	return errors.Is(err, jetstream.ErrStreamNotFound) || errors.Is(err, jetstream.ErrConsumerNotFound) ||
		errors.Is(err, jetstream.ErrConsumerDeleted) || errors.Is(err, jetstream.ErrNoStreamResponse) ||
		errors.Is(err, natsgo.ErrNoResponders)
}

// DeleteStream removes the stream and every notification in it. Only tests and
// disaster-recovery drills need it; the scheduler repairs the loss.
func (b *Broker) DeleteStream(ctx context.Context) error {
	return b.js.DeleteStream(ctx, b.opts.Stream)
}
