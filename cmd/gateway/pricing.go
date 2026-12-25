package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"

	"github.com/zapway/zapway/configs"
	"github.com/zapway/zapway/internal/pricing"
)

const (
	// defaultPricingOverrideName is the override file looked up beside the
	// database when -pricing-override is not set. In the compose stack that is
	// /data/pricing.override.yaml on the gateway-data volume, so it survives an
	// image upgrade.
	defaultPricingOverrideName = "pricing.override.yaml"
	// maxPricingOverrideBytes bounds the override file; a larger file is a
	// startup error and is never read in full.
	maxPricingOverrideBytes = 1 << 20
)

// pricingOverridePath returns the override file path and whether the operator
// named it explicitly. A default path may be absent; an explicit one may not.
func pricingOverridePath(cfg config) (path string, explicit bool) {
	if cfg.PricingOverride != "" {
		return cfg.PricingOverride, true
	}
	return filepath.Join(filepath.Dir(cfg.DBPath), defaultPricingOverrideName), false
}

// loadPricing builds the price catalogue from the embedded file plus the
// operator override file.
func loadPricing(cfg config, log *slog.Logger) (*pricing.Catalog, error) {
	return loadPricingFrom(configs.PricingYAML(), cfg, log)
}

// loadPricingFrom is loadPricing with the base catalogue injected, so tests
// can swap the catalogue the way an upgrade does.
//
// A malformed or oversized override file is an error: silently ignoring it
// would silently mis-bill. A missing default file is fine; a missing explicit
// file is not. A partial override for a model the catalogue no longer has is a
// warning, never an error, so an upgrade cannot stop the gateway starting.
func loadPricingFrom(base []byte, cfg config, log *slog.Logger) (*pricing.Catalog, error) {
	cat, err := pricing.ParseCatalog(base)
	if err != nil {
		return nil, fmt.Errorf("embedded catalogue: %w", err)
	}

	path, explicit := pricingOverridePath(cfg)
	data, err := readOverrideFile(path)
	switch {
	case err == nil:
		es, perr := pricing.ParseOverrides(data)
		if perr != nil {
			return nil, fmt.Errorf("pricing override %s: %w", path, perr)
		}
		cat = cat.WithOverrides(es)
	case !explicit && (errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)):
		// The default path may be absent, or sit under something that is not a
		// directory (the store open reports that case with a better message).
		log.Info("no pricing override file; using the shipped catalogue", "override_file", path)
		path = ""
	default:
		return nil, fmt.Errorf("pricing override %s: %w", path, err)
	}

	info := cat.Info()
	warnings := cat.Warnings()
	log.Info("pricing loaded",
		"catalogue_version", info.Version,
		"catalogue_updated", info.Updated,
		"catalogue_models", info.Models,
		"override_file", path,
		"override_models", info.OverrideModels,
		"warnings", len(warnings),
	)
	for _, w := range warnings {
		log.Warn(w)
	}
	return cat, nil
}

// readOverrideFile reads at most maxPricingOverrideBytes; a larger file is
// rejected after reading one byte past the limit, not in full.
func readOverrideFile(path string) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // G304: the operator names this file by flag, env or the db directory
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxPricingOverrideBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxPricingOverrideBytes {
		return nil, fmt.Errorf("file is larger than %d bytes", maxPricingOverrideBytes)
	}
	return data, nil
}
