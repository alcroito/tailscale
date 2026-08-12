# containerboot Peer Relay Env Vars Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let `tailscale/tailscale` container users run a peer relay server by setting `TS_RELAY_SERVER_PORT` and `TS_RELAY_SERVER_STATIC_ENDPOINTS`, fixing tailscale/tailscale#18795.

**Architecture:** containerboot reads the two env vars in `configFromEnv`, parsing them into fields that mirror `ipn.MaskedPrefs`. After `tailscale up` has run, it writes the corresponding prefs over the LocalAPI with `EditPrefs`. The write must happen after `up`, because `tailscale up` passes a whole `ipn.Prefs` via `ipn.Options.UpdatePrefs` and `ipn/ipnlocal/local.go:3103` replaces the entire prefs struct with it, discarding anything the CLI does not know about.

**Tech Stack:** Go 1.26.5, `tailscale.com/ipn` prefs types, `tailscale.com/kube/localclient` (aliased `klc`) for the LocalAPI seam, standard `testing` package.

## Global Constraints

- Package `cmd/containerboot` is Linux-only. Every file in it starts with `//go:build linux` after the copyright header. New files must too.
- The dev machine is macOS. `go test ./cmd/containerboot/` **cannot run natively**; tests run in Docker. See "Running the tests" below.
- Do not add `TS_RELAY_SERVER_PORT` or `TS_RELAY_SERVER_STATIC_ENDPOINTS` to `settings.validate()`. No port-0 rejection, no reachability warning, no `TS_EXPERIMENTAL_VERSIONED_CONFIG_DIR` conflict check. Errors come only from parsing.
- Do not touch `cmd/tailscale/cli`. `upArgsT` is frozen (`cmd/tailscale/cli/up.go:174`).
- Do not touch the Kubernetes operator or the `PeerRelay` CRD.
- Do not make `TS_EXTRA_ARGS=--relay-server-port=...` work. That form keeps failing.
- Use `new(uint16(v))` for `*uint16` literals, matching `cmd/tailscale/cli/set.go:251` and `ipn/conf_test.go:96`.
- No new module dependencies. No `depaware.txt` change.
- Every commit message uses the repo's `pkg/path: summary` subject style, e.g. `cmd/containerboot: ...`.

## Running the tests

Typecheck, including test files, works on macOS:

```bash
GOOS=linux ./tool/go vet ./cmd/containerboot/
```

Executing the tests needs Linux, so they run in Docker. This was verified end to end before the plan was finalized:

```bash
docker run --rm -v "$PWD":/src -w /src \
  -v tsgomod:/go/pkg/mod -v tsgobuild:/root/.cache/go-build golang:1.26 \
  go test ./cmd/containerboot/ -run <TestName> -v
```

- Image `golang:1.26` reports `go1.26.5 linux/arm64`, which satisfies the `go 1.26.5` directive in `go.mod` with no toolchain download.
- The `tsgomod` and `tsgobuild` named volumes persist the module and build caches between runs. Without them every run recompiles the tree. Keep them on every invocation.
- **Baseline, measured on a clean tree at commit `9020cc427`:** `go test ./cmd/containerboot/` → `ok tailscale.com/cmd/containerboot 7.393s`. Any failure after your change is your change.
- `TestContainerBoot` prints a goroutine panic trace from its in-test HTTP server, `unsupported path "/localapi/v0/dns-config"` at `main_test.go:1609`. This is pre-existing and does **not** fail the test. Ignore it; do not "fix" it.
- `TestContainerBoot` is registered flaky (tailscale/tailscale#19380). If it fails once, re-run before concluding the change broke it.

Every "run the test" step below gives both the `vet` and the Docker command. Run both.

## File Structure

| File | Responsibility |
|---|---|
| `cmd/containerboot/settings.go` (modify) | Two new `settings` fields per env var, two pure parse helpers, wiring in `configFromEnv` |
| `cmd/containerboot/settings_test.go` (modify) | Unit tests for the two parse helpers |
| `cmd/containerboot/relayserver.go` (create) | `applyRelayServerPrefs`: settings → `ipn.MaskedPrefs` → `EditPrefs` |
| `cmd/containerboot/relayserver_test.go` (create) | Unit tests for `applyRelayServerPrefs` against `klc.FakeLocalClient` |
| `cmd/containerboot/main.go` (modify) | Env var docs in the header comment; one call site after the auth loop |
| `cmd/containerboot/main_test.go` (modify) | Fake LocalAPI records `EditPrefs` bodies; boot test case proving ordering |

Three tasks, one per layer: parsing, applying, wiring. Each ends with tests that pass on its own.

---

### Task 1: Parse the env vars into settings

**Files:**
- Modify: `cmd/containerboot/settings.go` (struct at :25-89, `configFromEnv` at :90-195, helpers near :465)
- Test: `cmd/containerboot/settings_test.go`

**Interfaces:**
- Consumes: `defaultEnvStringPointer(name string) *string` (`settings.go:465`), which returns nil when the env var is absent and a pointer to the value (possibly `""`) when present.
- Produces:
  - `settings.RelayServerPortSet bool`, `settings.RelayServerPort *uint16`
  - `settings.RelayServerStaticEndpointsSet bool`, `settings.RelayServerStaticEndpoints []netip.AddrPort`
  - `parseRelayServerPort(v *string) (*uint16, bool, error)`
  - `parseRelayServerStaticEndpoints(v *string) ([]netip.AddrPort, bool, error)`

Both helpers return `(value, set, err)`. `set` reports whether the env var was present at all. A present-but-empty var yields `(nil, true, nil)`, which later means "clear the pref and disable the relay".

- [ ] **Step 1: Write the failing tests**

Append to `cmd/containerboot/settings_test.go`:

```go
func Test_parseRelayServerPort(t *testing.T) {
	strp := func(s string) *string { return &s }
	tests := []struct {
		name    string
		in      *string
		want    *uint16
		wantSet bool
		wantErr bool
	}{
		{name: "unset", in: nil, want: nil, wantSet: false},
		{name: "empty disables", in: strp(""), want: nil, wantSet: true},
		{name: "port", in: strp("44000"), want: new(uint16(44000)), wantSet: true},
		{name: "zero is a random port", in: strp("0"), want: new(uint16(0)), wantSet: true},
		{name: "not a number", in: strp("nope"), wantErr: true},
		{name: "out of range", in: strp("70000"), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, gotSet, err := parseRelayServerPort(tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseRelayServerPort() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if gotSet != tt.wantSet {
				t.Errorf("parseRelayServerPort() set = %v, want %v", gotSet, tt.wantSet)
			}
			switch {
			case got == nil && tt.want == nil:
			case got == nil || tt.want == nil:
				t.Errorf("parseRelayServerPort() = %v, want %v", got, tt.want)
			case *got != *tt.want:
				t.Errorf("parseRelayServerPort() = %d, want %d", *got, *tt.want)
			}
		})
	}
}

func Test_parseRelayServerStaticEndpoints(t *testing.T) {
	strp := func(s string) *string { return &s }
	tests := []struct {
		name    string
		in      *string
		want    []netip.AddrPort
		wantSet bool
		wantErr bool
	}{
		{name: "unset", in: nil, want: nil, wantSet: false},
		{name: "empty clears", in: strp(""), want: nil, wantSet: true},
		{
			name:    "one v4",
			in:      strp("192.0.2.1:44000"),
			want:    []netip.AddrPort{netip.MustParseAddrPort("192.0.2.1:44000")},
			wantSet: true,
		},
		{
			name: "v4 and v6",
			in:   strp("192.0.2.1:44000,[2001:db8::1]:44000"),
			want: []netip.AddrPort{
				netip.MustParseAddrPort("192.0.2.1:44000"),
				netip.MustParseAddrPort("[2001:db8::1]:44000"),
			},
			wantSet: true,
		},
		{name: "missing port", in: strp("192.0.2.1"), wantErr: true},
		{name: "unbracketed v6", in: strp("2001:db8::1:44000"), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, gotSet, err := parseRelayServerStaticEndpoints(tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseRelayServerStaticEndpoints() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if gotSet != tt.wantSet {
				t.Errorf("parseRelayServerStaticEndpoints() set = %v, want %v", gotSet, tt.wantSet)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("parseRelayServerStaticEndpoints() = %v, want %v", got, tt.want)
			}
		})
	}
}
```

Add `"slices"` to the import block of `settings_test.go` (it currently imports `net/netip`, `os`, `strings`, `testing` — `net/netip` is already there).

- [ ] **Step 2: Run the tests to verify they fail**

```bash
GOOS=linux ./tool/go vet ./cmd/containerboot/
```
Expected: FAIL, `undefined: parseRelayServerPort` and `undefined: parseRelayServerStaticEndpoints`.

- [ ] **Step 3: Add the settings fields**

In `cmd/containerboot/settings.go`, inside the `settings` struct, immediately after the `CertShareMode string` field (the last field, around :88):

```go
	// RelayServerPortSet reports whether TS_RELAY_SERVER_PORT was set. When
	// true and RelayServerPort is nil, the peer relay server is explicitly
	// disabled.
	RelayServerPortSet bool
	RelayServerPort    *uint16

	// RelayServerStaticEndpointsSet reports whether
	// TS_RELAY_SERVER_STATIC_ENDPOINTS was set. When true and
	// RelayServerStaticEndpoints is empty, any previously advertised static
	// endpoints are cleared.
	RelayServerStaticEndpointsSet bool
	RelayServerStaticEndpoints    []netip.AddrPort
```

- [ ] **Step 4: Write the parse helpers**

In `cmd/containerboot/settings.go`, next to `defaultEnvStringPointer` (around :470):

```go
// parseRelayServerPort parses the value of TS_RELAY_SERVER_PORT as returned by
// defaultEnvStringPointer. The returned bool reports whether the env var was
// set at all; a set but empty value returns a nil port, which disables the peer
// relay server.
func parseRelayServerPort(v *string) (*uint16, bool, error) {
	if v == nil {
		return nil, false, nil
	}
	if *v == "" {
		return nil, true, nil
	}
	port, err := strconv.ParseUint(*v, 10, 16)
	if err != nil {
		return nil, false, fmt.Errorf("invalid TS_RELAY_SERVER_PORT %q: %w", *v, err)
	}
	return new(uint16(port)), true, nil
}

// parseRelayServerStaticEndpoints parses the value of
// TS_RELAY_SERVER_STATIC_ENDPOINTS as returned by defaultEnvStringPointer. The
// returned bool reports whether the env var was set at all; a set but empty
// value returns no endpoints, which clears any previously advertised ones.
func parseRelayServerStaticEndpoints(v *string) ([]netip.AddrPort, bool, error) {
	if v == nil {
		return nil, false, nil
	}
	if *v == "" {
		return nil, true, nil
	}
	var eps []netip.AddrPort
	for s := range strings.SplitSeq(*v, ",") {
		ap, err := netip.ParseAddrPort(s)
		if err != nil {
			return nil, false, fmt.Errorf("invalid TS_RELAY_SERVER_STATIC_ENDPOINTS entry %q: %w", s, err)
		}
		eps = append(eps, ap)
	}
	return eps, true, nil
}
```

`fmt`, `strconv`, `strings`, and `net/netip` are already imported by `settings.go`.

- [ ] **Step 5: Run the tests to verify they pass**

```bash
GOOS=linux ./tool/go vet ./cmd/containerboot/
docker run --rm -v "$PWD":/src -w /src \
  -v tsgomod:/go/pkg/mod -v tsgobuild:/root/.cache/go-build golang:1.26 \
  go test ./cmd/containerboot/ -run 'Test_parseRelayServer' -v
```
Expected: vet clean; `Test_parseRelayServerPort` and `Test_parseRelayServerStaticEndpoints` PASS.

- [ ] **Step 6: Wire the helpers into configFromEnv**

In `cmd/containerboot/settings.go`, in `configFromEnv`, after the `isInCertShareMode` block and before the `parseAcceptDNS` comment block (around :168):

```go
	relayPort, relayPortSet, err := parseRelayServerPort(defaultEnvStringPointer("TS_RELAY_SERVER_PORT"))
	if err != nil {
		return nil, err
	}
	cfg.RelayServerPort, cfg.RelayServerPortSet = relayPort, relayPortSet

	relayEps, relayEpsSet, err := parseRelayServerStaticEndpoints(defaultEnvStringPointer("TS_RELAY_SERVER_STATIC_ENDPOINTS"))
	if err != nil {
		return nil, err
	}
	cfg.RelayServerStaticEndpoints, cfg.RelayServerStaticEndpointsSet = relayEps, relayEpsSet
```

Do not add anything to `settings.validate()`.

- [ ] **Step 7: Verify the package still builds and existing tests pass**

```bash
GOOS=linux ./tool/go vet ./cmd/containerboot/
docker run --rm -v "$PWD":/src -w /src \
  -v tsgomod:/go/pkg/mod -v tsgobuild:/root/.cache/go-build golang:1.26 \
  go test ./cmd/containerboot/ -run 'Test_parse|TestConfigFromEnv' -v
```
Expected: vet clean, all listed tests PASS.

- [ ] **Step 8: Commit**

```bash
git add cmd/containerboot/settings.go cmd/containerboot/settings_test.go
git commit -m "cmd/containerboot: parse TS_RELAY_SERVER_PORT and TS_RELAY_SERVER_STATIC_ENDPOINTS

Read the two env vars into settings, distinguishing unset from
explicitly-empty so that an empty value can clear the pref.

Nothing consumes these fields yet.

Updates #18795"
```

---

### Task 2: Apply the prefs over the LocalAPI

**Files:**
- Create: `cmd/containerboot/relayserver.go`
- Test: `cmd/containerboot/relayserver_test.go`

**Interfaces:**
- Consumes: the four `settings` fields from Task 1; `klc.LocalClient` from `tailscale.com/kube/localclient` (`kube/localclient/local-client.go:21`), whose `EditPrefs(ctx context.Context, mp *ipn.MaskedPrefs) (*ipn.Prefs, error)` method is what we call; `klc.FakeLocalClient` (`kube/localclient/fake-client.go:12`), which records every call in its `EditPrefsCalls []*ipn.MaskedPrefs` field.
- Produces: `applyRelayServerPrefs(ctx context.Context, lc klc.LocalClient, cfg *settings) error`

- [ ] **Step 1: Write the failing test**

Create `cmd/containerboot/relayserver_test.go`:

```go
// Copyright (c) Tailscale Inc & contributors
// SPDX-License-Identifier: BSD-3-Clause

//go:build linux

package main

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"testing"

	"tailscale.com/ipn"
	klc "tailscale.com/kube/localclient"
)

func TestApplyRelayServerPrefs(t *testing.T) {
	tests := []struct {
		name          string
		cfg           *settings
		wantCallCount int
		wantMasked    *ipn.MaskedPrefs
	}{
		{
			name:          "neither set",
			cfg:           &settings{},
			wantCallCount: 0,
		},
		{
			name: "port only",
			cfg: &settings{
				RelayServerPortSet: true,
				RelayServerPort:    new(uint16(44000)),
			},
			wantCallCount: 1,
			wantMasked: &ipn.MaskedPrefs{
				RelayServerPortSet: true,
				Prefs:              ipn.Prefs{RelayServerPort: new(uint16(44000))},
			},
		},
		{
			name: "endpoints only",
			cfg: &settings{
				RelayServerStaticEndpointsSet: true,
				RelayServerStaticEndpoints:    []netip.AddrPort{netip.MustParseAddrPort("192.0.2.1:44000")},
			},
			wantCallCount: 1,
			wantMasked: &ipn.MaskedPrefs{
				RelayServerStaticEndpointsSet: true,
				Prefs: ipn.Prefs{
					RelayServerStaticEndpoints: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.1:44000")},
				},
			},
		},
		{
			name: "both",
			cfg: &settings{
				RelayServerPortSet:            true,
				RelayServerPort:               new(uint16(44000)),
				RelayServerStaticEndpointsSet: true,
				RelayServerStaticEndpoints:    []netip.AddrPort{netip.MustParseAddrPort("192.0.2.1:44000")},
			},
			wantCallCount: 1,
			wantMasked: &ipn.MaskedPrefs{
				RelayServerPortSet:            true,
				RelayServerStaticEndpointsSet: true,
				Prefs: ipn.Prefs{
					RelayServerPort:            new(uint16(44000)),
					RelayServerStaticEndpoints: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.1:44000")},
				},
			},
		},
		{
			name: "port explicitly disabled",
			cfg: &settings{
				RelayServerPortSet: true,
				RelayServerPort:    nil,
			},
			wantCallCount: 1,
			wantMasked: &ipn.MaskedPrefs{
				RelayServerPortSet: true,
				Prefs:              ipn.Prefs{RelayServerPort: nil},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lc := &klc.FakeLocalClient{}
			if err := applyRelayServerPrefs(context.Background(), lc, tt.cfg); err != nil {
				t.Fatalf("applyRelayServerPrefs() error = %v", err)
			}
			if got := len(lc.EditPrefsCalls); got != tt.wantCallCount {
				t.Fatalf("got %d EditPrefs calls, want %d", got, tt.wantCallCount)
			}
			if tt.wantCallCount == 0 {
				return
			}
			got, want := lc.EditPrefsCalls[0], tt.wantMasked
			if got.RelayServerPortSet != want.RelayServerPortSet {
				t.Errorf("RelayServerPortSet = %v, want %v", got.RelayServerPortSet, want.RelayServerPortSet)
			}
			switch {
			case got.Prefs.RelayServerPort == nil && want.Prefs.RelayServerPort == nil:
			case got.Prefs.RelayServerPort == nil || want.Prefs.RelayServerPort == nil:
				t.Errorf("RelayServerPort = %v, want %v", got.Prefs.RelayServerPort, want.Prefs.RelayServerPort)
			case *got.Prefs.RelayServerPort != *want.Prefs.RelayServerPort:
				t.Errorf("RelayServerPort = %d, want %d", *got.Prefs.RelayServerPort, *want.Prefs.RelayServerPort)
			}
			if got.RelayServerStaticEndpointsSet != want.RelayServerStaticEndpointsSet {
				t.Errorf("RelayServerStaticEndpointsSet = %v, want %v",
					got.RelayServerStaticEndpointsSet, want.RelayServerStaticEndpointsSet)
			}
			if !slices.Equal(got.Prefs.RelayServerStaticEndpoints, want.Prefs.RelayServerStaticEndpoints) {
				t.Errorf("RelayServerStaticEndpoints = %v, want %v",
					got.Prefs.RelayServerStaticEndpoints, want.Prefs.RelayServerStaticEndpoints)
			}
		})
	}
}

type errEditPrefsClient struct {
	klc.FakeLocalClient
}

func (c *errEditPrefsClient) EditPrefs(ctx context.Context, mp *ipn.MaskedPrefs) (*ipn.Prefs, error) {
	return nil, errors.New("boom")
}

func TestApplyRelayServerPrefsError(t *testing.T) {
	cfg := &settings{RelayServerPortSet: true, RelayServerPort: new(uint16(44000))}
	err := applyRelayServerPrefs(context.Background(), &errEditPrefsClient{}, cfg)
	if err == nil {
		t.Fatal("applyRelayServerPrefs() error = nil, want non-nil")
	}
}
```

- [ ] **Step 2: Run the test to verify it fails**

```bash
GOOS=linux ./tool/go vet ./cmd/containerboot/
```
Expected: FAIL, `undefined: applyRelayServerPrefs`.

- [ ] **Step 3: Write the implementation**

Create `cmd/containerboot/relayserver.go`:

```go
// Copyright (c) Tailscale Inc & contributors
// SPDX-License-Identifier: BSD-3-Clause

//go:build linux

package main

import (
	"context"
	"fmt"
	"log"

	"tailscale.com/ipn"
	klc "tailscale.com/kube/localclient"
)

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

- [ ] **Step 4: Run the test to verify it passes**

```bash
GOOS=linux ./tool/go vet ./cmd/containerboot/
docker run --rm -v "$PWD":/src -w /src \
  -v tsgomod:/go/pkg/mod -v tsgobuild:/root/.cache/go-build golang:1.26 \
  go test ./cmd/containerboot/ -run 'TestApplyRelayServerPrefs' -v
```
Expected: vet clean; `TestApplyRelayServerPrefs` (all subtests) and `TestApplyRelayServerPrefsError` PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/containerboot/relayserver.go cmd/containerboot/relayserver_test.go
git commit -m "cmd/containerboot: add applyRelayServerPrefs

Translate the peer relay settings into an ipn.MaskedPrefs and write them
over the LocalAPI. Not called yet.

Updates #18795"
```

---

### Task 3: Wire it into the boot sequence and document it

**Files:**
- Modify: `cmd/containerboot/main.go` (header comment near :45, call site after :592)
- Modify: `cmd/containerboot/main_test.go` (`localAPI` struct at :1482, prefs handler at :1587-1599, `phase` struct at :74-111, assertion block at :1323-1336, `tests` map)

**Interfaces:**
- Consumes: `applyRelayServerPrefs(ctx, lc klc.LocalClient, cfg *settings) error` from Task 2; `klc.New(*local.Client) klc.LocalClient` (`kube/localclient/local-client.go:37`), already used at `main.go:908`.
- Produces: nothing for later tasks. This is the last task.

The call site goes after the `isTwoStepConfigAuthOnce` block at `main.go:586-592`. By that line `tailscale up` has run in every mode that runs it: `isTwoStepConfigAlwaysAuth` calls `authTailscale` at `main.go:508`, `isTwoStepConfigAuthOnce` calls it inside `authLoop`, and `isOneStepConfig` never runs `up`. One unconditional call covers all three.

- [ ] **Step 1: Make the fake LocalAPI record EditPrefs bodies**

In `cmd/containerboot/main_test.go`, add a field to the `localAPI` struct (:1482), inside the mutex-guarded section alongside `notify`:

```go
	sync.Mutex
	cond      *sync.Cond
	notify    *ipn.Notify
	editPrefs []*ipn.MaskedPrefs
```

Replace the `PATCH` case of the `/localapi/v0/prefs` handler (:1594-1599) with:

```go
		case "PATCH":
			var mp ipn.MaskedPrefs
			if err := json.NewDecoder(r.Body).Decode(&mp); err != nil {
				panic(fmt.Sprintf("decoding MaskedPrefs: %v", err))
			}
			lc.Lock()
			lc.editPrefs = append(lc.editPrefs, &mp)
			lc.Unlock()
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(&ipn.Prefs{})
			return
```

Add an accessor plus a summary helper next to the `localAPI` methods:

```go
// relayPrefsSummaries returns a stable string form of the relay-related
// fields of every ipn.MaskedPrefs sent to EditPrefs so far. A string is used
// rather than comparing ipn.MaskedPrefs values because netip.AddrPort has
// unexported fields that cmp.Diff refuses to traverse.
func (lc *localAPI) relayPrefsSummaries() []string {
	lc.Lock()
	defer lc.Unlock()
	var out []string
	for _, mp := range lc.editPrefs {
		port := "nil"
		if mp.Prefs.RelayServerPort != nil {
			port = strconv.Itoa(int(*mp.Prefs.RelayServerPort))
		}
		out = append(out, fmt.Sprintf("portSet=%v port=%s endpointsSet=%v endpoints=%v",
			mp.RelayServerPortSet, port, mp.RelayServerStaticEndpointsSet,
			mp.Prefs.RelayServerStaticEndpoints))
	}
	return out
}
```

`encoding/json`, `fmt`, `strconv`, and `sync` are already imported by `main_test.go`.

- [ ] **Step 2: Add the phase assertion**

Add a field to the `phase` struct (after `WantLog string`, :99):

```go
		// WantRelayPrefs are the relay-related EditPrefs calls containerboot
		// should have made by the end of this phase, as formatted by
		// localAPI.relayPrefsSummaries.
		WantRelayPrefs []string
```

Inside the existing `tstest.WaitFor` block that checks `WantKubeSecret` (:1323), add before the `WantKubeSecret` check:

```go
					if p.WantRelayPrefs != nil {
						got := env.lapi.relayPrefsSummaries()
						if diff := cmp.Diff(got, p.WantRelayPrefs); diff != "" {
							return fmt.Errorf("unexpected relay EditPrefs calls (-got+want):\n%s", diff)
						}
					}
```

- [ ] **Step 3: Add the failing boot test case**

In the `tests` map in `main_test.go`, after the `"authkey"` case (which ends at :166), add:

```go
		"relay_server": func(env *testEnv) testCase {
			return testCase{
				// Peer relay configured via env vars. The relay flags must not
				// appear in the 'tailscale up' argv; they are applied over the
				// LocalAPI after up has run, because up replaces all prefs.
				Env: map[string]string{
					"TS_AUTHKEY":                       "tskey-key",
					"TS_RELAY_SERVER_PORT":             "44000",
					"TS_RELAY_SERVER_STATIC_ENDPOINTS": "192.0.2.1:44000",
				},
				Phases: []phase{
					{
						WantCmds: []string{
							"/usr/bin/tailscaled --socket=/tmp/tailscaled.sock --state=mem: --statedir=/tmp --tun=userspace-networking",
							"/usr/bin/tailscale --socket=/tmp/tailscaled.sock up --accept-dns=false --authkey=tskey-key",
						},
					},
					{
						Notify: runningNotify,
						WantRelayPrefs: []string{
							"portSet=true port=44000 endpointsSet=true endpoints=[192.0.2.1:44000]",
						},
					},
				},
			}
		},
```

The first phase asserts the relay settings do **not** reach `tailscale up`. The second asserts the `EditPrefs` call happens only after the node reaches Running, which is what proves it survives `up`.

- [ ] **Step 4: Run the test to verify it fails**

```bash
GOOS=linux ./tool/go vet ./cmd/containerboot/
docker run --rm -v "$PWD":/src -w /src \
  -v tsgomod:/go/pkg/mod -v tsgobuild:/root/.cache/go-build golang:1.26 \
  go test ./cmd/containerboot/ -run 'TestContainerBoot/relay_server' -v
```
Expected: vet clean; the test FAILS with a diff showing zero relay `EditPrefs` calls against one expected, because nothing calls `applyRelayServerPrefs` yet.

- [ ] **Step 5: Add the call site**

In `cmd/containerboot/main.go`, immediately after the `isTwoStepConfigAuthOnce` block that ends at :592 and before the `// Remove any serve config ...` comment at :594:

```go
	if err := applyRelayServerPrefs(ctx, klc.New(client), cfg); err != nil {
		return err
	}
```

`klc` is already imported at `main.go:150`.

- [ ] **Step 6: Run the test to verify it passes**

```bash
GOOS=linux ./tool/go vet ./cmd/containerboot/
docker run --rm -v "$PWD":/src -w /src \
  -v tsgomod:/go/pkg/mod -v tsgobuild:/root/.cache/go-build golang:1.26 \
  go test ./cmd/containerboot/ -run 'TestContainerBoot/relay_server' -v
```
Expected: PASS.

- [ ] **Step 7: Run the whole package to check for regressions**

```bash
docker run --rm -v "$PWD":/src -w /src \
  -v tsgomod:/go/pkg/mod -v tsgobuild:/root/.cache/go-build golang:1.26 \
  go test ./cmd/containerboot/
```
Expected: `ok tailscale.com/cmd/containerboot`, matching the ~7.4s baseline. Existing cases must be unaffected, since `applyRelayServerPrefs` returns immediately when neither env var is set.

- [ ] **Step 8: Document the env vars**

In `cmd/containerboot/main.go`, insert into the header comment list directly after the `TS_EXTRA_ARGS` entry at :45:

```go
//   - TS_RELAY_SERVER_PORT: the UDP port for the peer relay server to bind to,
//     on all interfaces. Explicitly setting it to an empty value disables the
//     peer relay server. Note that the port must be reachable from outside the
//     container: publish it (docker run -p 44000:44000/udp) or use host
//     networking. Behind NAT, also set TS_RELAY_SERVER_STATIC_ENDPOINTS, since
//     the relay would otherwise advertise only the container's private address.
//   - TS_RELAY_SERVER_STATIC_ENDPOINTS: comma-separated IP:port endpoints to
//     advertise as candidates for relay connections, for example
//     "192.0.2.1:44000,[2001:db8::1]:44000". Only relevant when
//     TS_RELAY_SERVER_PORT is set. Explicitly setting it to an empty value
//     clears any previously advertised endpoints.
```

- [ ] **Step 9: Final verification**

```bash
GOOS=linux ./tool/go vet ./cmd/containerboot/
docker run --rm -v "$PWD":/src -w /src \
  -v tsgomod:/go/pkg/mod -v tsgobuild:/root/.cache/go-build golang:1.26 \
  go test ./cmd/containerboot/
```
Expected: vet clean, all tests PASS.

- [ ] **Step 10: Commit**

```bash
git add cmd/containerboot/main.go cmd/containerboot/main_test.go
git commit -m "cmd/containerboot: apply peer relay prefs after 'tailscale up'

'tailscale up' passes a whole ipn.Prefs via ipn.Options.UpdatePrefs, which
LocalBackend.Start uses to replace the entire prefs struct. Any pref the up
CLI doesn't know about is therefore dropped on every container start that
runs up with an authkey.

Apply the peer relay prefs over the LocalAPI after the auth loop completes
so they survive, and document the two env vars.

Fixes #18795"
```

---

## Before opening the PR

- [ ] Drop the two working documents, which should not be part of the upstream PR:

```bash
git rm docs/superpowers/specs/2026-08-12-containerboot-peer-relay-design.md \
       docs/superpowers/plans/2026-08-12-containerboot-peer-relay-env.md
git commit -m "docs: remove working design and plan documents"
```

- [ ] Confirm the branch contains only `cmd/containerboot/` changes: `git diff --stat main`.
- [ ] Note in the PR description that `TS_EXTRA_ARGS=--relay-server-port=...` still fails by design, and that users must publish the UDP port or use host networking.
