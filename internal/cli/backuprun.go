package cli

import (
	"context"
	"fmt"
	"time"

	"github.com/tosinshada/pg-lifeboat/internal/backup"
	"github.com/tosinshada/pg-lifeboat/internal/buildinfo"
	"github.com/tosinshada/pg-lifeboat/internal/config"
	"github.com/tosinshada/pg-lifeboat/internal/crypt"
	"github.com/tosinshada/pg-lifeboat/internal/heartbeat"
	"github.com/tosinshada/pg-lifeboat/internal/manifest"
	"github.com/tosinshada/pg-lifeboat/internal/retention"
	"github.com/tosinshada/pg-lifeboat/internal/storage"
)

// interruptedHeartbeatTimeout bounds the failure heartbeat sent after an
// interrupt or termination signal.
const interruptedHeartbeatTimeout = 5 * time.Second

// backupOutcome is everything one backup run produced: the backup itself,
// then retention, then the heartbeat.
type backupOutcome struct {
	// Result is nil when the run stopped before its manifest was written.
	Result *backup.Result
	// Err is the backup's own failure; nil when the manifest was written.
	Err error
	// Retention is nil when retention is off or did not run.
	Retention *retention.Report
	// Interrupted is true when the run was stopped by a signal.
	Interrupted bool
}

// succeeded reports whether the heartbeat should report success.
func (o backupOutcome) succeeded() bool {
	return o.Err == nil && o.Result != nil && o.Result.Manifest.Status == manifest.StatusComplete &&
		(o.Retention == nil || o.Retention.Err == nil)
}

// exitError maps the outcome to the error the command returns.
func (o backupOutcome) exitError() error {
	if o.Err != nil {
		return o.Err
	}
	m := o.Result.Manifest
	if o.Retention != nil && o.Retention.Err != nil {
		return fmt.Errorf("backup set %s was stored with status %s, but retention failed: %w", m.SetID, m.Status, o.Retention.Err)
	}
	switch m.Status {
	case manifest.StatusComplete:
		return nil
	case manifest.StatusPartial:
		return &PartialError{Err: fmt.Errorf("backup set %s is partial: %s", m.SetID, partialReason(m))}
	default:
		return fmt.Errorf("backup set %s failed: no database was stored", m.SetID)
	}
}

// warnIdentity tells the operator that a backup container needs no
// identity.
func (st *state) warnIdentity(cfg *config.Config) {
	if cfg.IdentityGiven {
		st.logger.Warn(config.EnvEncryptionIdentity + " is set, but backups need only " + config.EnvEncryptionRecipients +
			"; do not give the identity to the backup container")
	}
}

// backupOnce runs one backup with retention and the heartbeat. It is shared
// by the backup command and every scheduled run.
func (st *state) backupOnce(ctx context.Context, cfg *config.Config) backupOutcome {
	var out backupOutcome
	store, err := st.opts.OpenStore(ctx, cfg.Storage)
	if err != nil {
		out.Err = err
	} else {
		deps := backup.Deps{
			Connect: st.connectSource,
			Store:   store,
			Run:     st.opts.RunTool,
			Now:     st.opts.Now,
			Logger:  st.logger,
			Version: buildinfo.String(),
		}
		if cfg.Encryption.Enabled() {
			deps.Stage = crypt.Age{Recipients: cfg.Encryption.Recipients}
			deps.Encryption = manifest.AgeEncryption(cfg.Encryption.RecipientStrings())
		}
		out.Result, out.Err = backup.Run(ctx, cfg, deps)
		if out.Err == nil && cfg.Retention.Configured() {
			layout := storage.Layout{Prefix: cfg.Storage.Prefix, Server: cfg.ServerName}
			st.logger.Info("applying retention", "rules", cfg.Retention.String())
			rep := retention.Run(ctx, store, layout, cfg.Retention, st.opts.Now().UTC(), false, st.logger)
			out.Retention = &rep
			if rep.Err != nil {
				st.logger.Error("retention failed", "error", rep.Err.Error())
			} else {
				st.logger.Info("retention applied", "deleted", len(rep.Deleted))
			}
		}
	}
	out.Interrupted = ctx.Err() != nil
	st.sendHeartbeat(ctx, cfg, out)
	return out
}

// sendHeartbeat reports the outcome when a heartbeat URL is configured. A
// delivery failure is logged and changes nothing else.
func (st *state) sendHeartbeat(ctx context.Context, cfg *config.Config, out backupOutcome) {
	if !cfg.Heartbeat.IsSet() {
		return
	}
	client := heartbeat.New(cfg.Heartbeat.URL(), buildinfo.Version)
	client.HTTP = st.opts.HTTPClient
	ok := out.succeeded()
	var err error
	if out.Interrupted {
		hctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), interruptedHeartbeatTimeout)
		defer cancel()
		err = client.ReportOnce(hctx, false)
		ok = false
	} else {
		err = client.Report(ctx, ok)
	}
	if err != nil {
		st.logger.Warn("heartbeat not delivered", "error", err.Error())
		return
	}
	st.logger.Info("heartbeat sent", "heartbeat", client.Host(), "success", ok)
}
