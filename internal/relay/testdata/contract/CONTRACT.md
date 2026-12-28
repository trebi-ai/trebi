# trebi-relay/1

This document is the published contract between a paired phone (the Trebi app, `trebi-ui/mobile/relay`) and `trebid` (`internal/relay`). The cloud carries these bytes as opaque `relay_frame.bytes` (see `internal/cloudlink/testdata/contract/CONTRACT.md`, "Relay"). The fixtures in this directory define the exact bytes. `vectors_test.go` writes `handshake.v1.json`, `records.v1.json`, `direct.v1.json`, and `yamux.v1.json` with `-update` and checks them on every run. `TestPairVectors` does the same for `pair.v2.json`. `sas-words.v1.json` is written by hand, and `TestSASWordsVector` checks it. `TestAdvertiseTXT` writes `discovery.v1.json` in the same way. The Rust tests check the same files. A change is a coordinated release: change this repository first, then re-vendor into `trebi-ui/mobile/relay/contract/` byte-identical.

## Pairing link

`pair-link.v1.json` has the valid and the invalid cases. The form is:

```text
https://pair.trebi.ai/#v=1&a=<api host>&d=<device id>&k=<daemon key>&p=<psk>&c=<claim>&o=<offer id>&n=<machine name>
```

- The fragment is `application/x-www-form-urlencoded`. A browser never sends the fragment to a server.
- `k` is the daemon static X25519 public key. `p` is the pairing psk. Both are base64url with no padding, and both decode to 32 bytes.
- `a` is `host[:port]` of the cloud api. A release build allows only `trebi.ai` and its subdomains, with no port, over `https`. A debug build also allows `127.0.0.1`, `localhost`, and `10.0.2.2` (the Android emulator host) with any port, over `http`.
- `c` is the one-time claim. The phone trades it for a phone token at `POST /v1/clients`.
- `o` is the offer id. `n` is the machine name for the screen.
- The error codes are `not_pair_link`, `version`, `missing_field`, `bad_key`, and `host_not_allowed`.

### Backup address

A network can block the Cloudflare IPs of `trebi.ai` and leave the `workers.dev` address of the same Worker open. The link always names the main host. The app has a fixed map from the main host to the backup host. The map is the only source of backup hosts: the app never takes a `workers.dev` host from a link, because any person can deploy a `workers.dev` Worker.

| Main host | Backup host |
|---|---|
| `staging-api.trebi.ai` | `trebi-cloud-api-staging.ocral.workers.dev` |
| `api.trebi.ai` | `trebi-cloud-api.ocral.workers.dev` |

Each valid `release` case in `pair-link.v1.json` has `api_fallback`: the backup address, or `null` when the host has no entry. The app tries the main address first. It tries the backup address only when the connection does not open: a dial error, a DNS error, a TLS handshake error, or a connect timeout of 8 seconds. An HTTP answer never moves the app to the backup address. The signature and the Noise handshake have no host, so the same credentials work on both addresses. `internal/cloudlink/testdata/contract/CONTRACT.md`, "Addresses", has the daemon side.

## Handshake

The pattern is `Noise_IKpsk2_25519_ChaChaPoly_BLAKE2s`. The phone is the initiator. The prologue is `trebi-relay/1`, one NUL byte, and the device id in ASCII.

1. Message 1 (phone to daemon) carries the phone static key and this JSON payload: `{"v":1,"client_id":"…","offer":"<offer id or empty>","name":"…","platform":"ios|android|machine","app_version":"…"}`.
2. The daemon reads the phone static key from message 1. A known key selects the psk of that phone. An unknown key with a live `offer` selects the offer psk. Anything else is refused. `client_id` must be the cloud id of the phone token that opened the socket.
3. Message 2 (daemon to phone) carries `{"v":1,"machine":"…","daemon_version":"…","min_app_version":"…","scope":"full|read","client_psk":"<base64, pairing only>"}`. `min_app_version` is the lowest app version that the daemon supports. The daemon accepts an older app, so that the app can tell the person to update it. A daemon before this field omits the key, and the app reads an empty value. `client_psk` is standard base64 of 32 bytes. The phone uses it as the psk of every later session.
4. The phone sends one control record `{"type":"ready"}` first. This proves that the phone has the psk. The daemon makes the pairing only after it reads this record. The daemon then sends its own `{"type":"ready"}`.

A relay session needs phone access on and the grant `remote_access` of the plan. Without them, the daemon refuses each relay session. A direct session needs no plan (see "Direct transport").

When the daemon refuses, it sends no message 2. It sends `relay_close{reason:"refused"}`, and the cloud closes the phone socket with `4409`. A handshake must finish in 15 seconds.

`handshake.v1.json` has fixed static keys, fixed ephemeral private keys (the 32 bytes that the key generator reads), the psk, the prologue, both payloads, both messages, and four transport messages. Its responder static key is also the key of the vector in `discovery.v1.json`.

## Records

Each Noise transport message holds one record. The plaintext of a record is at most 16,384 bytes, type byte included. The first plaintext byte is the record type:

| Type | Meaning |
|---|---|
| `0x00` | mux bytes |
| `0x01` | control JSON |

Control messages: `{"type":"ready"}` (once per side, first), `{"type":"error","code":"revoked|scope_changed|daemon_stopping"}`, and `{"type":"direct","v":1,"addrs":[…]}` (see "Direct transport"). An error record ends the session. A side ignores a control type that it does not know. A record of another type, an empty record, or a decrypt failure ends the session. Noise nonces make a replayed or reordered message fail.

`records.v1.json` has one record of each type with its ciphertext (they continue the initiator cipher of `handshake.v1.json`), and the record sizes for a split of 1, 16,383, 16,384, and 40,000 mux bytes. The base64 of a full message is about 21,900 chars.

## Mux

The `0x00` records form one ordered byte stream. yamux (`github.com/hashicorp/yamux` framing) runs on it with the default windows (256 KiB). A side must not grow its windows past 256 KiB. The phone is the client and opens all streams. `yamux.v1.json` has the frames of one stream: open, data, accept, data, and close in both directions.

## Streams

Each stream carries HTTP/1.1, as the webview sends it. The `Host` header is `127.0.0.1:<port>` of the loopback proxy in the app. The daemon serves each stream with the same root handler as its loopback listener (the API and the embedded UI). The actor is `mobile:<phone name>`. The daemon removes `X-Trebi-Run-Token` from each request.

## Apps

The phone shows the apps of a machine on a second loopback origin, apart from the origin of the UI. `apps.v1.json` has the cases.

- The apps origin maps `/m/<machine>/apps/<name>/…` to the stream path `/_relay/apps/<name>/…`, and `/m/<machine>/_t/…` to `/_t/…`. The mark `/_relay` tells the daemon that the request is for an app of a phone.
- The apps origin refuses `/m/<machine>/v1/…`, `/m/<machine>/mcp`, `/m/<machine>/a/…`, and a path with `..`. The UI origin refuses `/m/<machine>/apps/…` and `/m/<machine>/_relay/…`.
- The `Host` header is `127.0.0.1:<port>` of the apps origin. A request that changes data, a socket, and a call of a page send `Origin: http://127.0.0.1:<port>` or no `Origin`.
- The daemon removes the headers of `headers_removed`. The viewer is the person of the phone. A machine peer, and a phone with no person, get 404.
- A phone sees only an app of a workspace of its person that opens on the private network, that is allowed, and that the person can open. Another app is 404. An app that waits for approval is 403 `needs_approval`.
- A phone with the scope `read` gets 403 `read_only` for a write or a socket to the service of an app.
- A daemon with this path has `apps.relay` in the `features` of `GET /v1/system/health`.
- The outer frames do not change.

## Sessions

- A session ends when the phone socket closes. A new socket makes a new handshake. There is no rekey in v1.
- At most 8 sessions per phone and 32 in total.
- A phone with the scope `read` can use only `GET`, `HEAD`, and `OPTIONS`.

## Machines

Another Trebi machine of the same account can be the initiator in place of a phone (the peer link). It reads the same pairing link, with the same rules, and gets its client token from `POST /v1/clients/peers` (`internal/cloudlink/testdata/contract/CONTRACT.md`, "Machine clients"). Then it runs the same handshake, records, mux, and streams as a phone.

- `hello.platform` is `machine`. `hello.name` is the name of the source machine. `hello.app_version` is the Trebi version of the source machine.
- The target serves each stream with the actor `machine:<name>`. The scope is always `full`.
- The source sends a request for the person at its UI. It never sends a request of an agent, a job, or the assistant. The target removes `X-Trebi-Machine` from each request, so a request never goes on to a third machine.
- A machine uses only the relay in v1. It does not use the direct transport.

## Discovery

A phone on the same network finds its machine with mDNS (RFC 6762) before it opens a direct session. The daemon publishes one DNS-SD service while `mobile.direct.discover` is on (the default) and the direct listener is open. `discovery.v1.json` has the service type, the TXT keys, and one vector.

- The service type is `_trebi._tcp` in `local.`. On each interface that accepts multicast, the daemon answers PTR, SRV, TXT, A, and AAAA questions on `224.0.0.251:5353` and `[ff02::fb]:5353`.
- The SRV port is the port of the direct listener (`mobile.direct.port`, default 7434). The A and AAAA records hold the addresses of the direct listener, with the rules of "Direct control record".
- The instance label is `Trebi-<id>`, and the SRV target is `trebi-<id>.local.`. The phone reads `id` from the TXT record. It does not read the instance label or the SRV target.
- No record holds a user name or a host name.

The TXT record has three strings, in this order:

| Key | Value |
|---|---|
| `v` | `1`, the format of the TXT record |
| `id` | the first 16 hex digits of the SHA-256 of the daemon static public key (the 32 bytes of `k` in the pairing link), in lowercase |
| `p` | the port of the direct listener, in decimal |

The phone has the daemon static public key from its pairing (`Credentials.daemon_key`), so it finds its machine also when the machine has no cloud link. It compares the hash of that key with `id`. It then connects to an address of the A or AAAA records on port `p`, and runs the direct handshake.

`discovery.v1.json` has one vector: the daemon static public key, the SHA-256 of the key, its first 16 digits, and the TXT record at the default port.

## Direct transport

A phone on the same network as the machine can skip the cloud. The direct path runs the same session as the relay: the same pattern, the same prologue (`trebi-relay/1`, NUL, device id), the same records, the same yamux settings, and the same HTTP streams. Only the transport changes.

- The transport is plain TCP. Noise gives confidentiality and identity, so there is no TLS.
- Each Noise message has a 2-byte big-endian length before it. The length is 1 to 65,535. A length of 0 or a close inside a frame ends the session. A sender never frames an empty message or a message longer than 65,535 bytes.
- The phone is the initiator. The daemon listens on `mobile.direct.port` (default 7434) on all interfaces. The `/v1` listener stays on `127.0.0.1`.
- A session accepts only a phone that is already paired. The Noise initiator static key must be a stored phone key, `hello.client_id` must be the cloud id of that phone, and the stored psk of that phone must decrypt. A phone that paired on the same network has no cloud id: `hello.client_id` is then the `client_id` of its credentials. The daemon never uses an offer psk on the direct path. An unknown key or a removed phone gets no message 2: the daemon closes the connection. The one other connection is a pairing (see "Pairing on the same network").
- The prologue has the device id of the credentials. A phone that paired before the machine had a cloud link has an empty device id, and the daemon also accepts that prologue on the direct path.
- A direct session needs no plan. The daemon opens the direct listener when `mobile.direct.enabled` is on. It ends the direct sessions when the setting turns off and when it stops.
- The daemon side has a handshake limit of 5 seconds and at most 4 handshakes in flight from one remote IP. Direct sessions count toward the limits in "Sessions".

### Direct control record

After its `ready` record on a relay session, the daemon sends `{"type":"direct","v":1,"addrs":["192.168.1.10:7434","[fd7a:115c:a1e0::1]:7434"]}`. It sends it again when its addresses change. Each entry is `host:port`, and an IPv6 host is in brackets. The list has at most 8 entries. An empty list means that there is no direct path now. The daemon announces only the addresses that a phone on the same network can reach: RFC 1918, `100.64.0.0/10` (Tailscale and other VPNs), and IPv6 ULA. It never announces loopback or link-local addresses. The daemon sends no record when it has no direct listener. A phone that does not know the record ignores it, as for any control type.

The phone tries all addresses at the same time. It keeps the first that completes the handshake and the `ready` exchange, and it closes the others. Suggested limits on the phone: 300 ms to connect, 20 s for the handshake. The phone keeps the relay session open as the fallback. When the direct session fails, the phone uses the relay and tries direct again after the next `direct` record or a backoff.

`direct.v1.json` has framing cases (message to framed bytes), one stream of two framed messages read in small chunks, one `direct` control record sealed with the r2i cipher of `handshake.v1.json` (after its transport list), and bad cases for the reader and the writer.

## Pairing on the same network

A device with no link pairs on the direct port. An admin compares three words on the two screens and approves. It needs no cloud link and no plan. A daemon with this path has `pair.v2` in the `features` of `GET /v1/system/health`. `pair.v2.json` has fixed keys, the nonce, the three messages, the words, the records, and the codes.

### Connection

The phone first sends 3 bytes: `0x00 0x00` (a frame of length 0) and the version `0x02`. A daemon before this path closes the connection on those bytes. All messages after them are frames as in "Direct transport".

The pattern is `Noise_XX_25519_ChaChaPoly_BLAKE2s`. The phone is the initiator. The prologue is `trebi-pair/2`. There is no psk.

1. Message 1 (phone to daemon) has no payload.
2. Message 2 (daemon to phone) carries `{"v":2,"commit":"<base64>"}`. `commit` is BLAKE2s-256 of a fresh random nonce of 32 bytes that the daemon keeps.
3. Message 3 (phone to daemon) carries `{"v":2,"name":"…","platform":"ios|android|desktop|machine","app_version":"…","nonce":"<base64>"}`. `nonce` is 32 fresh random bytes of the phone.

The handshake has the time limit and the per-IP limit of "Direct transport". After message 3, the daemon sends records (see "Records"). The phone sends nothing more: a byte or a close ends the request.

The daemon static key is in message 2. The phone stores it and checks that it equals `daemon_key` of the credentials.

### Words

The daemon sends `{"type":"pair_wait","nonce":"<base64>"}`. The phone checks that BLAKE2s-256 of this nonce equals `commit`, and it stops the pairing when it does not. Each side then computes the words from the handshake hash followed by the daemon nonce (64 bytes).

The words are 33 bits: the first 33 bits of BLAKE2s-256(input || `trebi-sas`), 11 bits for each word. `sas-words.v1.json` has the list of 2048 words and three vectors.

The commit is necessary. Without it, a device in the middle can try keys until the words of its two handshakes agree.

### Answer

After an approval, the daemon sends `{"type":"pair_ok"}` and then `{"type":"credentials","client_id":"…","psk":"<base64>","machine":"…","scope":"full|read","person":"…","daemon_key":"<base64>","device_id":"…","api":"…"}`. `psk` and `daemon_key` are standard base64 of 32 bytes. `device_id` and `api` are empty when the machine has no cloud link. The daemon then closes the connection. The phone uses the credentials for a direct session.

Otherwise, the daemon sends one `{"type":"error","code":"…"}` record and closes:

| Code | Meaning |
|---|---|
| `pair_denied` | An admin refused the request. |
| `pair_expired` | No admin answered in 5 minutes. |
| `pair_refused` | The daemon does not take the request: a bad platform, more than 3 requests that wait, more than 10 requests in 10 minutes, or phone access is off. |

The daemon keeps a request in memory only. A request that ends without an approval leaves no paired phone.
