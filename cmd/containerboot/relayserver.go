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
