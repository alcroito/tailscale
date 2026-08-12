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
		{
			name: "endpoints explicitly cleared",
			cfg: &settings{
				RelayServerStaticEndpointsSet: true,
				RelayServerStaticEndpoints:    nil,
			},
			wantCallCount: 1,
			wantMasked: &ipn.MaskedPrefs{
				RelayServerStaticEndpointsSet: true,
				Prefs:                         ipn.Prefs{RelayServerStaticEndpoints: nil},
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

var errEditPrefsBoom = errors.New("boom")

func (c *errEditPrefsClient) EditPrefs(ctx context.Context, mp *ipn.MaskedPrefs) (*ipn.Prefs, error) {
	return nil, errEditPrefsBoom
}

func TestApplyRelayServerPrefsError(t *testing.T) {
	cfg := &settings{RelayServerPortSet: true, RelayServerPort: new(uint16(44000))}
	err := applyRelayServerPrefs(context.Background(), &errEditPrefsClient{}, cfg)
	if !errors.Is(err, errEditPrefsBoom) {
		t.Fatalf("applyRelayServerPrefs() error = %v, want wrapped %v", err, errEditPrefsBoom)
	}
}
