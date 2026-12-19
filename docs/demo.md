# Demo

## Automated

```powershell
node scripts/demo.mjs
```

This starts a disposable stack with synthetic data, shows seven situations, checks each one, and removes the stack:

1. An event is stored, queued, signed and delivered, and the receiver verifies the signature.
2. Repeating a request does not create a second event; the same key with another body gets 409.
3. A receiver that fails twice gets three attempts.
4. A permanent rejection is not retried.
5. A dead-lettered delivery is replayed after the receiver is repaired.
6. NATS stops, and events are still accepted and later delivered.
7. A worker is killed in the middle of a request, and another attempt completes the delivery.

To look around in the dashboard afterwards, add `--keep`. The script then prints the address, a random password for that stack, and the command that removes it.

## In the dashboard

[Start the stack and create an account](runbook.md#start), then:

1. Create a project named Orders.
2. Add an endpoint with the URL `http://receiver:8090/fail/2`. Keep the signing secret.
3. Create an API key with the scope `events:write`.
4. [Send an event](runbook.md#send-an-event).
5. Open Deliveries, and watch the attempts: 503, 503, then 200.
6. Add an endpoint with `http://receiver:8090/status/503` and 2 attempts, and send another event with a new `Idempotency-Key`. The delivery ends as dead-lettered.
7. Change that endpoint's URL to `http://receiver:8090/ok` and replay the delivery. The new delivery links to the original.
8. Open the audit log to see who did what.

## Screenshots

The images in the README come from the browser tests. This command takes them again and writes them to `test/e2e/test-results/screenshots`:

```powershell
node test/e2e/run.mjs --screenshots
```
