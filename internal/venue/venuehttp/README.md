# `internal/venue/venuehttp`

## Overview
`internal/venue/venuehttp` provides shared fail-closed HTTP and WebSocket endpoint validation, read-only `POST` RPC transport, bounded body reading, redirect refusal, quote-only transport enforcement, and log/error secret scrubbing for v2 venue and ingest adapters using [internal/spec](../../spec/README.md) (`VenueSpec.AllowedEndpointsByEnv` and `VenueSpec.ReadOrAuthPostEndpointsByEnv`).

## Invariants
- Registry-enforced endpoint allowlisting: `[base_url.go:ParseAllowedEndpoint]` and `[mode_host.go:RequireAllowedEndpoint]` validate URLs against `VenueSpec.AllowedEndpointsByEnv[env]`, rejecting nil registries, invalid `Env`, unknown venues, missing hosts, non-ASCII hosts or empty DNS labels (`[base_url.go:ErrEndpointHostNotAllowed]`), userinfo, query strings, fragments, non-empty `RawPath`, and `..`, `//`, or `\` in paths (`[base_url.go:ErrEndpointNotAllowed]`). Empty paths normalize to `"/"` when matching `EndpointSpec{Path: "/"}`, and `(Scheme, Host)` must match an allowlisted entry including explicit ports alongside a boundary-safe path prefix match.
- Loopback-only insecure schemes: `[mode_host.go:RequireAllowedEndpoint]` permits `"http"` and `"ws"` only when `[base_url.go:IsLoopbackHost]` holds for `u.Hostname()` AND the endpoint is explicitly registered in `AllowedEndpointsByEnv[env]`; all other non-`https`/`wss` endpoints fail with `[base_url.go:ErrInsecureScheme]`.
- Read-only RPC POST discipline: `[read_rpc.go:PostReadRPC]` accepts `[read_rpc.go:ReadRPCRequest]`, rejects `nil` `*http.Client` (never falling back to `http.DefaultClient`) or `nil` `*spec.Registry`, verifies an exact `(Scheme, Host, Path)` match in `VenueSpec.ReadOrAuthPostEndpointsByEnv[req.Env]`, enforces clean paths and HTTPS (or registered loopback HTTP), constructs the request via `http.NewRequestWithContext` (`read_rpc_post`), sets `Content-Type: application/json; charset=utf-8` plus copied headers, and executes `client.Do`.
- Transport & body bounds: `[transport.go:ReadBounded]` bounds response reads with caller-supplied errors, `[transport.go:RefuseRedirects]` blocks HTTP redirects, and `[transport.go:QuoteOnlyTransport]` delegates host/path verification to `staysOnServer` (`[transport.go:QuoteOnlyTransport.RoundTrip]`) and closes refused request bodies.
- Secret & URL redaction: `[base_url.go:URLForLog]` strips userinfo, query, and fragments; `[scrub.go:Scrubber.Text]` and `[scrub.go:Scrubber.Error]` redact named query/form parameters and raw or query-escaped secrets without altering non-matching errors.

## Side Effects
- Holds `"market_net"` and `"read_rpc_post"` in `spec/arch/policy.json` (permitted to read via `http.Client.Do` and construct `POST` read-RPC requests via `http.NewRequestWithContext` without `exec_net` or `live_order_submit`). Performs zero filesystem writes, process spawns, or environment reads.

## Verification
- Run: `go test -race ./internal/venue/venuehttp/...`
