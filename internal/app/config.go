// Package app puts dlish together: it reads the environment, checks what it needs, wires the
// packages to each other, and starts and stops them in order.
package app

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"
)

// Config comes from the environment. Everything else is set in the interface.
type Config struct {
	Addr      string // DLISH_ADDR
	ConfigDir string // DLISH_CONFIG_DIR
	MediaDir  string // DLISH_MEDIA_DIR
	// SuppressAuth signs everyone in, for local development. SUPPRESS_AUTH.
	SuppressAuth bool
}

// ReadConfig reads the environment through getenv, which is os.Getenv except in tests.
func ReadConfig(getenv func(string) string) (Config, error) {
	or := func(name, fallback string) string {
		if value := strings.TrimSpace(getenv(name)); value != "" {
			return value
		}
		return fallback
	}
	cfg := Config{Addr: or("DLISH_ADDR", ":8425"), ConfigDir: or("DLISH_CONFIG_DIR", "/config"), MediaDir: or("DLISH_MEDIA_DIR", "/media")}
	var err error
	// Relative folders would change meaning with the folder dlish is started from.
	if cfg.ConfigDir, err = filepath.Abs(cfg.ConfigDir); err != nil {
		return cfg, fmt.Errorf("DLISH_CONFIG_DIR: %w", err)
	}
	if cfg.MediaDir, err = filepath.Abs(cfg.MediaDir); err != nil {
		return cfg, fmt.Errorf("DLISH_MEDIA_DIR: %w", err)
	}
	host, _, err := net.SplitHostPort(cfg.Addr)
	if err != nil {
		return cfg, fmt.Errorf("DLISH_ADDR must look like :8425 or 127.0.0.1:8425, not %q", cfg.Addr)
	}
	if cfg.SuppressAuth, err = strconv.ParseBool(or("SUPPRESS_AUTH", "false")); err != nil {
		return cfg, errors.New("SUPPRESS_AUTH must be true or false")
	}
	if cfg.SuppressAuth && !isLoopback(host) {
		return cfg, fmt.Errorf("SUPPRESS_AUTH lets anyone in, so it needs a loopback address: set DLISH_ADDR=127.0.0.1:8425, not %q", cfg.Addr)
	}
	return cfg, nil
}

func isLoopback(host string) bool {
	address, err := netip.ParseAddr(host)
	return host == "localhost" || err == nil && address.IsLoopback()
}

func (cfg Config) database() string { return filepath.Join(cfg.ConfigDir, "dlish.db") }
