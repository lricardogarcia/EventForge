package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/term"

	"github.com/lricardogarcia/EventForge/internal/adapters/crypto"
	"github.com/lricardogarcia/EventForge/internal/adapters/nats"
	"github.com/lricardogarcia/EventForge/internal/adapters/postgres"
	"github.com/lricardogarcia/EventForge/internal/config"
	"github.com/lricardogarcia/EventForge/internal/domain/auth"
	"github.com/lricardogarcia/EventForge/internal/domain/deliveries"
	"github.com/lricardogarcia/EventForge/internal/domain/organizations"
	"github.com/lricardogarcia/EventForge/internal/platform/ids"
)

func runMigrate(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: eventforge migrate up|down|status")
	}
	cfg, err := config.Load(config.RoleCLI, os.Getenv)
	if err != nil {
		return err
	}
	m, err := postgres.NewMigrator(cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer func() { _ = m.Close() }()
	switch args[0] {
	case "up":
		v, err := m.Up(ctx)
		if err != nil {
			return fmt.Errorf("migrate up: %w", err)
		}
		fmt.Println("schema version", v)
	case "down":
		v, err := m.Down(ctx)
		if err != nil {
			return fmt.Errorf("migrate down: %w", err)
		}
		fmt.Println("schema version", v)
	case "status":
		cur, target, err := m.Version(ctx)
		if err != nil {
			return fmt.Errorf("migrate status: %w", err)
		}
		fmt.Printf("schema version %d, latest %d\n", cur, target)
	default:
		return fmt.Errorf("unknown migrate action %q", args[0])
	}
	return nil
}

func openAdminStore(ctx context.Context) (*postgres.Store, error) {
	cfg, err := config.Load(config.RoleCLI, os.Getenv)
	if err != nil {
		return nil, err
	}
	return postgres.Open(ctx, cfg.DatabaseURL, 2, nats.DefaultSubject)
}

func runBootstrap(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("bootstrap", flag.ContinueOnError)
	email := fs.String("email", "", "owner email address")
	org := fs.String("organization", "", "organization name")
	stdin := fs.Bool("password-stdin", false, "read the password from standard input")
	if err := fs.Parse(args); err != nil {
		return err
	}
	address, err := auth.NormalizeEmail(*email)
	if err != nil {
		return err
	}
	name, err := organizations.ValidateName("organization", *org)
	if err != nil {
		return err
	}
	hash, err := passwordHash(ctx, *stdin)
	if err != nil {
		return err
	}
	store, err := openAdminStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	o := organizations.Organization{ID: ids.New(), Name: name}
	if _, err := store.Bootstrap(ctx, address, hash, o); err != nil {
		return err
	}
	fmt.Printf("owner account created\norganization_id=%s\n", o.ID)
	return nil
}

func runMember(ctx context.Context, args []string) error {
	if len(args) == 0 || (args[0] != "add" && args[0] != "reset-password") {
		return errors.New("usage: eventforge member add|reset-password [flags]")
	}
	fs := flag.NewFlagSet("member "+args[0], flag.ContinueOnError)
	email := fs.String("email", "", "account email address")
	stdin := fs.Bool("password-stdin", false, "read the password from standard input")
	orgFlag, roleFlag := new(string), new(string)
	if args[0] == "add" {
		orgFlag = fs.String("organization-id", "", "organization UUID")
		roleFlag = fs.String("role", "", "owner, admin or viewer")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	address, err := auth.NormalizeEmail(*email)
	if err != nil {
		return err
	}
	var (
		orgID uuid.UUID
		role  auth.Role
	)
	if args[0] == "add" {
		if orgID, err = uuid.Parse(*orgFlag); err != nil {
			return errors.New("--organization-id must be a UUID")
		}
		if role, err = auth.ParseRole(*roleFlag); err != nil {
			return err
		}
	}
	hash, err := passwordHash(ctx, *stdin)
	if err != nil {
		return err
	}
	store, err := openAdminStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	if args[0] == "reset-password" {
		if err := store.ResetPassword(ctx, address, hash); err != nil {
			return err
		}
		fmt.Println("password replaced and existing sessions revoked")
		return nil
	}
	created, err := store.AddMember(ctx, orgID, address, hash, role)
	if err != nil {
		return err
	}
	if created {
		fmt.Println("account created and added to the organization")
	} else {
		fmt.Println("existing account added to the organization; its password was not changed")
	}
	return nil
}

// passwordHash obtains a password without it ever appearing in the process
// arguments, the environment or the shell history.
func passwordHash(ctx context.Context, stdin bool) (string, error) {
	password, err := readPassword(stdin)
	if err != nil {
		return "", err
	}
	if err := auth.ValidatePassword(password); err != nil {
		return "", err
	}
	return crypto.NewHasher(1).Hash(ctx, password)
}

func readPassword(stdin bool) (string, error) {
	if stdin {
		line, err := bufio.NewReader(io.LimitReader(os.Stdin, 4096)).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		// Windows PowerShell prefixes piped text with a byte order mark.
		return strings.TrimRight(strings.TrimPrefix(line, "\ufeff"), "\r\n"), nil
	}
	fd := int(os.Stdin.Fd()) //nolint:gosec // descriptors are small
	if !term.IsTerminal(fd) {
		return "", errors.New("no terminal available: pass --password-stdin and pipe the password")
	}
	fmt.Fprint(os.Stderr, "Password: ")
	first, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", err
	}
	fmt.Fprint(os.Stderr, "Repeat password: ")
	second, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", err
	}
	if !bytes.Equal(first, second) {
		return "", errors.New("passwords do not match")
	}
	return string(first), nil
}

// runKeys re-encrypts signing secrets after a master key rotation.
func runKeys(ctx context.Context, args []string) error {
	if len(args) != 1 || args[0] != "reencrypt" {
		return errors.New("usage: eventforge keys reencrypt")
	}
	cfg, err := config.Load(config.RoleWorker, func(k string) string {
		if k == "NATS_URL" {
			return "unused" // this command never contacts the broker
		}
		return os.Getenv(k)
	})
	if err != nil {
		return err
	}
	keyring, err := crypto.NewKeyring(cfg.Webhooks.MasterKeys, cfg.Webhooks.ActiveMasterKey)
	if err != nil {
		return err
	}
	store, err := postgres.Open(ctx, cfg.DatabaseURL, 2, nats.DefaultSubject)
	if err != nil {
		return err
	}
	defer store.Close()
	n, err := store.ReencryptSecrets(ctx, cfg.Webhooks.ActiveMasterKey, func(id uuid.UUID, s deliveries.SealedSecret) (deliveries.SealedSecret, error) {
		plain, err := keyring.Open(id, s)
		if err != nil {
			return deliveries.SealedSecret{}, err
		}
		return keyring.Seal(id, plain)
	})
	if err != nil {
		return err
	}
	fmt.Printf("%d endpoint secrets now use master key version %d\n", n, cfg.Webhooks.ActiveMasterKey)
	return nil
}
