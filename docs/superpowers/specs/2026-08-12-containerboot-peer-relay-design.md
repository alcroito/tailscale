# containerboot peer relay env vars

Date: 2026-08-12
Target: upstream PR to tailscale/tailscale, addressing issue #18795

## Problem

`tailscale/tailscale` container users cannot configure a peer relay server.

`cmd/containerboot/tailscaled.go:145` appends `TS_EXTRA_ARGS` verbatim to the
`tailscale up` argv. `--relay-server-port` exists only on `tailscale set`
(`cmd/tailscale/cli/set.go:94`), so `tailscale up` fails to parse it and exits
with status 2, killing the container.

Adding the flag to `tailscale up` is not an option. `upArgsT` is frozen
(`cmd/tailscale/cli/up.go:174`) and `up.go:96` directs new flags to
`tailscale set`. Enrolling a pref in `up` also enrolls it in the
"respecify every non-default flag or error" check
(`checkForAccidentalSettingReverts`, `up.go:996`), which last broke
containerboot users badly enough to need a permanent hardcoded exception
(`up.go:1055-1063`, issue #12307).

The Kubernetes operator is unaffected: it runs containerboot in one-step
config mode with a `cap-<ver>.hujson` file, and `ipn.ConfigVAlpha` already
carries `RelayServerPort` (`ipn/conf.go:58-63`). Only plain Docker is stuck.

## Non-goals

- Any change to `cmd/tailscale/cli`.
- Any change to the Kubernetes operator or the `PeerRelay` CRD.
- Making existing `TS_EXTRA_ARGS=--relay-server-port=...` configs work.
  Those keep failing; users migrate to the new env vars.
- Runtime validation beyond what parsing inherently requires: no rejection
  of port 0, no reachability warning, no conflict check against
  `TS_EXPERIMENTAL_VERSIONED_CONFIG_DIR`.

## Constraint discovered during design

`tailscale up`'s non-edit path calls `localClient.Start(ctx,
ipn.Options{UpdatePrefs: prefs})` (`up.go:683`), and
`ipn/ipnlocal/local.go:3103-3106` replaces the entire prefs struct with that
value, preserving only `Persist`. The `justEdit` fast path that would
preserve unmentioned prefs is disabled whenever `authKeyOrFile != ""`
(`up.go:465-469`).

containerboot passes `--authkey=` on every start unless `TS_AUTH_ONCE=true`
(`tailscaled.go:120`). So prefs written before or independently of
`tailscale up` are discarded on every container restart. The relay prefs
must therefore be re-applied *after* `tailscale up`, on every boot.

## Configuration surface

Two env vars, named after the CLI flags they mirror:

- `TS_RELAY_SERVER_PORT` — UDP port for the peer relay server to bind to.
- `TS_RELAY_SERVER_STATIC_ENDPOINTS` — comma-separated `IP:port` list to
  advertise, e.g. `192.0.2.1:44000,[2001:db8::1]:44000`.

Both are read with `defaultEnvStringPointer` (`settings.go:465`) so that
unset and explicitly-empty are distinguishable, matching `TS_ROUTES`
(`settings.go:100`, documented at `main.go:30`).

`ipn.Prefs` already models the needed tri-state (`ipn/prefs.go:303-312`):
`RelayServerPort *uint16`, where nil disables the relay and a non-nil zero
means "pick a random unused port". `settings` mirrors `ipn.MaskedPrefs`
rather than inventing another encoding:

```go
// RelayServerPortSet reports whether TS_RELAY_SERVER_PORT was set. When
// true and RelayServerPort is nil, the relay server is explicitly disabled.
RelayServerPortSet bool
RelayServerPort    *uint16

RelayServerStaticEndpointsSet bool
RelayServerStaticEndpoints    []netip.AddrPort
```

| Env var state | Field state | Effect |
|---|---|---|
| unset | `Set: false` | pref untouched |
| `""` | `Set: true`, value nil/empty | pref cleared, relay disabled |
| `44000` | `Set: true`, value `&44000` | relay on port 44000 |

Parsing lives in `configFromEnv` (`settings.go:90`):
`strconv.ParseUint(v, 10, 16)` for the port, `netip.ParseAddrPort` over
`strings.SplitSeq(v, ",")` for the endpoints, matching `set.go:246-267`. A
malformed value returns an error from `configFromEnv` before `tailscaled`
starts. Nothing is added to `validate()`.

## Apply mechanism

New file `cmd/containerboot/relayserver.go`, matching containerboot's
one-topic-per-file layout:

```go
// applyRelayServerPrefs applies the peer relay server settings from
// TS_RELAY_SERVER_PORT and TS_RELAY_SERVER_STATIC_ENDPOINTS.
//
// It must run after 'tailscale up', which passes a whole ipn.Prefs via
// ipn.Options.UpdatePrefs and so discards any pref it doesn't know about.
func applyRelayServerPrefs(ctx context.Context, lc klc.LocalClient, cfg *settings) error {
	if !cfg.RelayServerPortSet && !cfg.RelayServerStaticEndpointsSet {
		return nil
	}
	mp := &ipn.MaskedPrefs{}
	if cfg.RelayServerPortSet {
		mp.RelayServerPortSet = true
		mp.Prefs.RelayServerPort = cfg.RelayServerPort
	}
	if cfg.RelayServerStaticEndpointsSet {
		mp.RelayServerStaticEndpointsSet = true
		mp.Prefs.RelayServerStaticEndpoints = cfg.RelayServerStaticEndpoints
	}
	log.Printf("Setting peer relay server prefs")
	if _, err := lc.EditPrefs(ctx, mp); err != nil {
		return fmt.Errorf("failed to set peer relay server prefs: %w", err)
	}
	return nil
}
```

It takes the `klc.LocalClient` interface (`kube/localclient/local-client.go:21`)
rather than `*local.Client`. That interface already declares `EditPrefs`,
`main.go:908` already wraps the client with `klc.New(client)`, and
`klc.FakeLocalClient` records `EditPrefsCalls`, so the function is unit
testable without a running `tailscaled`.

LocalAPI is used rather than shelling out to `tailscale set`, per the
direction noted at `main.go:484` ("Because we're still shelling out to
`tailscale up` to get access to its flag parser..."). It avoids a
subprocess, avoids CLI flag parsing, and gives typed errors.

## Placement

Call site in `main.go`, immediately after the `isTwoStepConfigAuthOnce`
block (`main.go:586-592`) and before the serve-config reset:

```go
if err := applyRelayServerPrefs(ctx, klc.New(client), cfg); err != nil {
    return err
}
```

By that line `tailscale up` has already run in every mode that runs it:
`isTwoStepConfigAlwaysAuth` calls `authTailscale` at `main.go:508`,
`isTwoStepConfigAuthOnce` calls it inside `authLoop`, and `isOneStepConfig`
never runs `up` at all. One unconditional call therefore covers all three
modes and always lands after the pref-replacing `Start`.

Rejected alternatives:

- Inside the `authTailscale` closure (`main.go:492-506`). Adjacent to the
  wipe it repairs, but guarded by `didLogin` and never reached in one-step
  config mode, so the env vars would be silently ignored there.
- Re-applying on IPN bus events. Nothing in containerboot works this way,
  it adds state to the notify loop at `main.go:695+`, and no need is
  reported.

## Data flow

env → `configFromEnv` parses into `settings` → `tailscaled` starts →
`tailscale up` runs and replaces prefs → `applyRelayServerPrefs` writes the
relay prefs over LocalAPI → the relayserver extension reconfigures
(`feature/relayserver/relayserver.go:206,220` react to the pref change).

## Error handling

An `EditPrefs` failure returns up through `run()` and containerboot exits
non-zero, so the container restarts rather than running silently without a
relay. Same posture as an existing `tailscaleSet` failure
(`main.go:589-591`).

The `!Set && !Set` early return keeps every existing deployment on its
current code path: no `EditPrefs` call is made unless a user opts in.

## Testing

**`relayserver_test.go`** — table test of `applyRelayServerPrefs` against
`klc.FakeLocalClient` (`kube/localclient/fake-client.go:16`), asserting on
`EditPrefsCalls`:

| Case | Expected |
|---|---|
| neither var set | zero `EditPrefs` calls |
| port only | one call, `RelayServerPortSet` true, port correct, endpoints mask false |
| endpoints only | one call, endpoints set, port mask false |
| both | one call, both masks true |
| port explicitly `""` | one call, `RelayServerPortSet` true, `RelayServerPort` nil |
| `EditPrefs` returns error | error propagated |

**`settings_test.go`** — `t.Setenv` plus `configFromEnv`, covering unset,
`""`, `44000`, `0`, and `notanumber` for the port, and valid and malformed
values for the endpoints. Today `settings_test.go` only tests
`parseAcceptDNS`, so this is the first test driving `configFromEnv` end to
end, and `configFromEnv` calls `validate()` and `tailscaledConfigFilePath()`.
If that needs excessive env scaffolding, the fallback is to extract the two
parses into pure helpers and test those directly. Decide during
implementation, take the simpler option.

**`main_test.go`** — the fake LocalAPI accepts `PATCH /localapi/v0/prefs`
but discards the body (`main_test.go:1594-1599`). Extend it to record the
decoded `ipn.MaskedPrefs`, then add a boot case with `TS_RELAY_SERVER_PORT`
set that asserts the recorded prefs. This is what proves the ordering, that
the write lands after `tailscale up` rather than being clobbered by it.
Without this case the central point of the design is untested.

## Docs

One entry in the containerboot header env var list (`main.go:45`, adjacent
to `TS_EXTRA_ARGS`), covering both vars, the unset-versus-empty semantics,
and the operational requirement: the UDP port must be published
(`-p 44000:44000/udp`) or the container run with host networking, and behind
NAT `TS_RELAY_SERVER_STATIC_ENDPOINTS` must carry the externally reachable
address. This is documentation, not a runtime check.

The reachability point matters because the relay discovers its advertised
endpoints from `netmon.LocalAddresses()`
(`net/udprelay/server.go:458-471`). Under default Docker bridge networking
that yields the container's `172.x` address, which no peer outside the host
can reach, so a port alone produces a relay that allocates unusable
endpoints.

## Dependencies

No `depaware.txt` change. `netip` and `klc` are already imported by the
package and no new module dependency is introduced.

## Note on this file

This spec is a working document for the branch. It should not be part of
the upstream PR.
