package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"

	"github.com/zapway/zapway/internal/admin"
	"github.com/zapway/zapway/internal/alerts"
	"github.com/zapway/zapway/internal/benchmark"
	"github.com/zapway/zapway/internal/datasets"
	"github.com/zapway/zapway/internal/guardcheck"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/skillrun"
	"github.com/zapway/zapway/internal/skilltrigger"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/tools"
)

// runReencrypt is -reencrypt-credentials: it rewrites every provider credential
// under the current master key. It returns the process exit code and logs
// counts and ids only.
func runReencrypt(ctx context.Context, cfg config, cipher *secrets.Cipher, log *slog.Logger) int {
	if cipher == nil {
		log.Error("re-encryption failed", "error", "GW_MASTER_KEY is not set")
		return 1
	}
	// Opening SQLite creates the file. A mistyped path must not report success
	// on an empty database and lead the operator to discard the old key.
	if cfg.DatabaseURL.IsZero() {
		if _, err := os.Stat(cfg.DBPath); errors.Is(err, fs.ErrNotExist) {
			log.Error("re-encryption failed", "error", "database file does not exist", "db_path", cfg.DBPath)
			return 1
		}
	}
	st, backend, err := openStore(ctx, cfg, log)
	if err != nil {
		log.Error("store failed to open", "backend", backend, "error", err)
		return 1
	}
	defer func() {
		if err := st.Close(); err != nil {
			log.Error("store failed to close", "error", err)
		}
	}()
	changed, total, err := reencryptCredentials(ctx, st, cipher)
	if err != nil {
		log.Error("re-encryption failed; nothing was changed", "error", err)
		return 1
	}
	log.Info("credentials re-encrypted", "reencrypted", changed, "total", total, "key_version", cipher.KeyVersion())
	return 0
}

// reencryptCredentials rewrites, in one transaction, every credential not under
// the current key. The transaction holds the config write lock, so a concurrent
// credential edit cannot be overwritten.
func reencryptCredentials(ctx context.Context, st store.Store, cipher *secrets.Cipher) (changed, total int, err error) {
	err = st.InTx(ctx, func(tx store.Store) error {
		creds, err := tx.ListAllCredentials(ctx)
		if err != nil {
			return err
		}
		total, changed = len(creds), 0
		for _, c := range creds {
			aad := secrets.CredentialAAD(c.ID)
			// Rows already current are opened too: success must mean that
			// every credential is readable without the previous key.
			plain, err := cipher.Decrypt(c.Ciphertext, aad)
			if err != nil {
				return fmt.Errorf("credential %s: %w", c.ID, err)
			}
			v, err := secrets.CiphertextKeyVersion(c.Ciphertext)
			if err != nil {
				return fmt.Errorf("credential %s: %w", c.ID, err)
			}
			if v == cipher.KeyVersion() {
				continue
			}
			if c.Ciphertext, err = cipher.Encrypt(plain, aad); err != nil {
				return fmt.Errorf("credential %s: %w", c.ID, err)
			}
			c.KeyVersion = cipher.KeyVersion()
			if _, err := tx.UpdateCredential(ctx, c); err != nil {
				return fmt.Errorf("credential %s: %w", c.ID, err)
			}
			changed++
		}
		servers, err := tx.ListMCPServers(ctx)
		if err != nil {
			return err
		}
		for _, m := range servers {
			if m.Secret == "" {
				continue
			}
			total++
			label := snapshot.MCPSecretLabel(m.ID, m.URL)
			plain, err := cipher.Open(m.Secret, label)
			if err != nil {
				return fmt.Errorf("mcp server %s: %w", m.ID, err)
			}
			if v, err := secrets.CiphertextKeyVersion(m.Secret); err == nil && v == cipher.KeyVersion() {
				continue
			}
			if m.Secret, err = cipher.Seal(plain, label); err != nil {
				return fmt.Errorf("mcp server %s: %w", m.ID, err)
			}
			if _, err := tx.UpdateMCPServer(ctx, m); err != nil {
				return fmt.Errorf("mcp server %s: %w", m.ID, err)
			}
			changed++
		}
		webTools, err := tx.ListAllTools(ctx)
		if err != nil {
			return err
		}
		for _, t := range webTools {
			if t.Secret == "" {
				continue
			}
			total++
			label := tools.Label(t.ID, t.URL)
			plain, err := cipher.Open(t.Secret, label)
			if err != nil {
				return fmt.Errorf("tool %s: %w", t.ID, err)
			}
			if v, err := secrets.CiphertextKeyVersion(t.Secret); err == nil && v == cipher.KeyVersion() {
				continue
			}
			sealed, err := cipher.Seal(plain, label)
			if err != nil {
				return fmt.Errorf("tool %s: %w", t.ID, err)
			}
			if err := tx.SetToolSecret(ctx, t.ID, sealed); err != nil {
				return fmt.Errorf("tool %s: %w", t.ID, err)
			}
			changed++
		}
		// Two-step login secrets.
		factors, err := tx.ListUserSecurity(ctx)
		if err != nil {
			return err
		}
		for _, f := range factors {
			if f.TOTPSecret == "" {
				continue
			}
			total++
			label := admin.TOTPSecretLabel(f.UserID)
			plain, err := cipher.Open(f.TOTPSecret, label)
			if err != nil {
				return fmt.Errorf("two-step login of user %s: %w", f.UserID, err)
			}
			if v, err := secrets.CiphertextKeyVersion(f.TOTPSecret); err == nil && v == cipher.KeyVersion() {
				continue
			}
			sealed, err := cipher.Seal(plain, label)
			if err != nil {
				return fmt.Errorf("two-step login of user %s: %w", f.UserID, err)
			}
			// Saving resets the used step, so a code could work once more for
			// as long as it lives.
			if err := tx.SaveTOTP(ctx, f.UserID, sealed, f.TOTPEnabled); err != nil {
				return fmt.Errorf("two-step login of user %s: %w", f.UserID, err)
			}
			changed++
		}
		// Alert channel secrets.
		channels, err := tx.ListAlertChannels(ctx)
		if err != nil {
			return err
		}
		for _, c := range channels {
			if c.Secret == "" {
				continue
			}
			total++
			label := alerts.SecretLabel(c.ID)
			plain, err := cipher.Open(c.Secret, label)
			if err != nil {
				return fmt.Errorf("alert channel %s: %w", c.ID, err)
			}
			if v, err := secrets.CiphertextKeyVersion(c.Secret); err == nil && v == cipher.KeyVersion() {
				continue
			}
			if c.Secret, err = cipher.Seal(plain, label); err != nil {
				return fmt.Errorf("alert channel %s: %w", c.ID, err)
			}
			if _, err := tx.UpdateAlertChannel(ctx, c); err != nil {
				return fmt.Errorf("alert channel %s: %w", c.ID, err)
			}
			changed++
		}
		guards, err := tx.ListGuardrails(ctx)
		if err != nil {
			return err
		}
		for _, g := range guards {
			if g.Secret == "" {
				continue
			}
			total++
			check, err := guardcheck.ParseCheck(g.Check)
			if err != nil {
				return fmt.Errorf("guardrail %s: %w", g.ID, err)
			}
			label := snapshot.GuardrailSecretLabel(g.ID, check)
			plain, err := cipher.Open(g.Secret, label)
			if err != nil {
				return fmt.Errorf("guardrail %s: %w", g.ID, err)
			}
			if v, err := secrets.CiphertextKeyVersion(g.Secret); err == nil && v == cipher.KeyVersion() {
				continue
			}
			if g.Secret, err = cipher.Seal(plain, label); err != nil {
				return fmt.Errorf("guardrail %s: %w", g.ID, err)
			}
			if _, err := tx.UpdateGuardrail(ctx, g); err != nil {
				return fmt.Errorf("guardrail %s: %w", g.ID, err)
			}
			changed++
		}
		versions, err := tx.ListAllDatasetVersions(ctx)
		if err != nil {
			return err
		}
		for _, v := range versions {
			total++
			label := datasets.Label(v.DatasetID, v.Number)
			plain, err := cipher.Open(v.Rows, label)
			if err != nil {
				return fmt.Errorf("dataset %s version %d: %w", v.DatasetID, v.Number, err)
			}
			if k, err := secrets.CiphertextKeyVersion(v.Rows); err == nil && k == cipher.KeyVersion() {
				continue
			}
			sealed, err := cipher.Seal(plain, label)
			if err != nil {
				return fmt.Errorf("dataset %s version %d: %w", v.DatasetID, v.Number, err)
			}
			if err := tx.SetDatasetVersionRows(ctx, v.DatasetID, v.Number, sealed); err != nil {
				return fmt.Errorf("dataset %s version %d: %w", v.DatasetID, v.Number, err)
			}
			changed++
		}
		// Benchmark settings and answers.
		reseal := func(sealed, label, what string, set func(string) error) error {
			total++
			plain, err := cipher.Open(sealed, label)
			if err == nil {
				if k, verr := secrets.CiphertextKeyVersion(sealed); verr == nil && k == cipher.KeyVersion() {
					return nil
				}
				if sealed, err = cipher.Seal(plain, label); err == nil {
					err = set(sealed)
				}
				changed++
			}
			if err != nil {
				return fmt.Errorf("benchmark %s: %w", what, err)
			}
			return nil
		}
		runs, err := tx.ListAllBenchmarks(ctx)
		if err != nil {
			return err
		}
		for _, b := range runs {
			if err := reseal(b.Settings, benchmark.Label(b.ID), b.ID, func(v string) error {
				return tx.SetBenchmarkSettings(ctx, b.ID, v)
			}); err != nil {
				return err
			}
		}
		results, err := tx.ListAllBenchmarkResults(ctx)
		if err != nil {
			return err
		}
		for _, c := range results {
			if c.Answer == "" {
				continue
			}
			if err := reseal(c.Answer, benchmark.Label(c.BenchmarkID, c.Row, c.Model), c.BenchmarkID, func(v string) error {
				return tx.SetBenchmarkAnswer(ctx, c.BenchmarkID, c.Row, c.Model, v)
			}); err != nil {
				return err
			}
		}
		// Skill runs' inputs, answers and steps.
		open := func(sealed, label, what string, set func(string) error) error {
			if sealed == "" {
				return nil
			}
			total++
			plain, err := cipher.Open(sealed, label)
			if err == nil {
				if k, verr := secrets.CiphertextKeyVersion(sealed); verr == nil && k == cipher.KeyVersion() {
					return nil
				}
				if sealed, err = cipher.Seal(plain, label); err == nil {
					err = set(sealed)
				}
				changed++
			}
			if err != nil {
				return fmt.Errorf("skill run %s: %w", what, err)
			}
			return nil
		}
		triggers, err := tx.ListSkillTriggers(ctx)
		if err != nil {
			return err
		}
		for _, t := range triggers {
			if err := open(t.Input, skilltrigger.InputLabel(t.ID), t.ID, func(v string) error {
				return tx.SetSkillTriggerInput(ctx, t.ID, v)
			}); err != nil {
				return err
			}
		}
		skillRuns, err := tx.ListAllSkillRuns(ctx)
		if err != nil {
			return err
		}
		for _, run := range skillRuns {
			input, output := run.Input, run.Output
			if err := open(run.Input, skillrun.InputLabel(run.ID), run.ID, func(v string) error { input = v; return nil }); err != nil {
				return err
			}
			if err := open(run.Output, skillrun.OutputLabel(run.ID), run.ID, func(v string) error { output = v; return nil }); err != nil {
				return err
			}
			if input != run.Input || output != run.Output {
				if err := tx.SetSkillRunContent(ctx, run.ID, input, output); err != nil {
					return err
				}
			}
		}
		steps, err := tx.ListAllSkillRunSteps(ctx)
		if err != nil {
			return err
		}
		for _, st := range steps {
			if err := open(st.Detail, skillrun.StepLabel(st.RunID, st.Seq), st.RunID, func(v string) error {
				st.Detail = v
				return tx.SaveSkillRunStep(ctx, st)
			}); err != nil {
				return err
			}
		}
		return nil
	})
	return changed, total, err
}
