# Threat model

## What is worth protecting

Event payloads, signing secrets, API keys, sessions, the audit trail, and the private network that the workers run in.

## Trust boundaries

1. The internet to the API: every request is untrusted until its session or API key is checked.
2. One organization to another: they share a database and must not see each other.
3. Workers to webhook receivers: the URL is chosen by a user, and the answer by a stranger.
4. Operators: whoever controls the host, the database or the master key is trusted.

## Threats and controls

| Threat | Control | Evidence |
|---|---|---|
| Webhook URL points at the internal network or cloud metadata | URL policy, check of every resolved address, pinned connection, no redirects | `TestParseRejectsUnsafeTargets`, `TestBlocksNamesResolvingInside`, `TestRedirectsAreNeverFollowed`, `FuzzParse` |
| DNS rebinding between check and use | The name is resolved once, and the connection uses that address | `TestRebindingHasNothingToRebind` |
| The demo exception reaches production | Startup fails | `TestRejectsUnsafeConfiguration`, chaos suite |
| Reading or changing another organization's data | Authorization in the application layer, scoped queries, composite foreign keys | `TestTenantIsolation`, `TestRolesAndScopes` |
| Password guessing | Argon2id, three shared counters, identical failures | `TestLoginThrottling`, `TestSessionSecurity` |
| Session theft or fixation | Opaque tokens stored as hashes, new token on sign-in, `HttpOnly`, strict CSP | `TestSessionSecurity`, `TestProductionCookieIsSecureAndHostLocked` |
| Cross-site request forgery | `SameSite=Lax` and an `Origin` check | `TestSessionSecurity` |
| Stolen database backup | Keys and tokens hashed; signing secrets encrypted with a key that is not in the database | `TestKeyringBindsSecretsToTheirEndpoint` |
| Forged or altered webhook | HMAC over the timestamp and the exact body | `TestVerify`, `TestSignMatchesOpenSSL` |
| Replayed webhook | Signed timestamp, stable delivery id; the receiver must check both | [Receiver example](delivery-semantics.md#verify-it) |
| Script injection through a payload or a name | React escaping, nonce CSP, JSON shown as text | Browser tests |
| SQL injection | Parameters everywhere | Review |
| Oversized or malformed input | Body limit of 256 KiB, strict JSON, length constraints in the database | `TestIngestionValidation` |
| A slow receiver exhausts the workers | Timeouts, a limit per endpoint, a cap on response size | `TestBackpressureDoesNotStarveOtherEndpoints`, `TestTimeoutsAndSizeLimits` |
| Secrets in logs | Nothing sensitive is logged | Chaos suite: "no credential or payload appears in any log" |
| Vulnerable dependency or image | Pinned versions, lockfiles, `govulncheck`, Trivy, Dependabot | [Security workflow](../.github/workflows/security.yml) |

## Accepted risks in v1.0

| Risk | Effect | What to do |
|---|---|---|
| API rate limits are kept in memory by each copy | With *n* copies, the limit is *n* times higher | Limit at the reverse proxy |
| Behind the dashboard, all browsers share one address until `TRUSTED_PROXY_CIDRS` is set | 50 failed sign-ins in 15 minutes block dashboard sign-in for everybody | Set it to your proxy's network |
| Compose uses `sslmode=disable` and a plain NATS connection on an internal Docker network | Someone with access to the host can read the traffic | Use TLS when the services are on different hosts |
| One database role for migrations and the application | A compromised process could change the schema | Use two roles |
| Isolation between organizations has no row-level security | A missing condition in a query would not be caught by PostgreSQL | Covered by tests; row-level security is a good next step |
| Payloads are stored unencrypted and without expiry | They are readable by whoever can read the database | Send references instead of personal data; encrypt the disk |
| No multi-factor authentication | A stolen password is enough | Restrict access to the dashboard by network |
| Response bodies are not stored | Diagnosis relies on the status code and the receiver's logs | By design: storing them would let a user read whatever a URL returns |
| Someone who can write to the database can alter the audit log | It is not tamper-proof | Export it to separate storage |
