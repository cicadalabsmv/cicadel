package accounts

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cicadalabsmv/cicadel/pkg/database"
	"github.com/cicadalabsmv/cicadel/pkg/observability"
	"github.com/lib/pq"
	"gorm.io/gorm"
)

// ImpersonationLifetime bounds an impersonation session. It is shorter than a
// normal session on purpose; start again to continue.
const ImpersonationLifetime = time.Hour

const browserActorKey = "accounts_actor_token"

var (
	// ErrForbidden reports that the acting user may not perform the action:
	// impersonation requires an active superuser.
	ErrForbidden = errors.New("accounts: not allowed")
	// ErrImpersonationTarget reports a target that cannot be impersonated:
	// the actor themself, an inactive user or another superuser.
	ErrImpersonationTarget = errors.New("accounts: this user cannot be impersonated")
)

// Impersonation is one audited "log in as" session. Rows are kept after the
// session ends and after either user is deleted, so the audit trail survives.
type Impersonation struct {
	ID             int64
	ActorID        int64
	ActorUsername  string
	TargetID       int64
	TargetUsername string
	Reason         string
	Started        time.Time
	// Ended is nil while the impersonation session may still be in use.
	Ended *time.Time
}

func (Impersonation) TableName() string { return "accounts_impersonations" }

// ImpersonationEvent carries an impersonation start or end, inside the
// transaction that recorded it.
type ImpersonationEvent struct {
	Impersonation Impersonation
	Tx            *gorm.DB
}

// SetStaff marks a user as staff. Staff is a flag for the application (for
// example to show back-office pages); it grants no permission by itself.
func (s *Service) SetStaff(ctx context.Context, id int64, staff bool) error {
	return s.setFlag(ctx, id, "staff", staff)
}

// SetSuperuser marks a user as a superuser: HasPermission allows every
// permission for an active superuser, and only superusers may impersonate.
// Removing the flag ends the user's impersonation sessions.
func (s *Service) SetSuperuser(ctx context.Context, id int64, superuser bool) error {
	return s.setFlag(ctx, id, "superuser", superuser)
}

func (s *Service) setFlag(ctx context.Context, id int64, column string, value bool) error {
	return database.Atomic(ctx, s.options.DB, func(tx *gorm.DB) error {
		result := tx.Model(&User{}).Where("id=?", id).Update(column, value)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		if column == "superuser" && !value {
			return s.endImpersonations(ctx, tx, "actor_id=?", id)
		}
		return nil
	})
}

// Impersonate starts an audited session in which actor acts as target, like
// "log in as" in Django admin add-ons. The actor must be an active superuser;
// the target must be active, not the actor and not a superuser. reason is
// required and recorded. The returned token is an account session for the
// target that ends after ImpersonationLifetime, when it is logged out or
// ended, or as soon as the actor is disabled or loses superuser.
// ImpersonationStarted is emitted inside the transaction.
func (s *Service) Impersonate(ctx context.Context, actorID, targetID int64, reason string) (string, Impersonation, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" || utf8.RuneCountInString(reason) > 500 || strings.ContainsAny(reason, "\x00") {
		return "", Impersonation{}, fmt.Errorf("accounts: an impersonation reason of 1 to 500 characters is required")
	}
	raw := token()
	var record Impersonation
	err := database.Atomic(ctx, s.options.DB, func(tx *gorm.DB) error {
		var users []User
		// Lock both rows in id order so concurrent changes cannot deadlock.
		if err := tx.Raw(lockedSelect(tx, "SELECT * FROM accounts_users WHERE id IN (?,?) ORDER BY id"), actorID, targetID).Scan(&users).Error; err != nil {
			return err
		}
		var actor, target User
		for _, u := range users {
			if u.ID == actorID {
				actor = u
			}
			if u.ID == targetID {
				target = u
			}
		}
		if actor.ID == 0 || !actor.Active || !actor.Superuser {
			return ErrForbidden
		}
		if target.ID == 0 || target.ID == actor.ID || !target.Active || target.Superuser {
			return ErrImpersonationTarget
		}
		record = Impersonation{ActorID: actor.ID, ActorUsername: actor.Username, TargetID: target.ID, TargetUsername: target.Username, Reason: reason}
		if err := tx.Raw(`INSERT INTO accounts_impersonations(actor_id,actor_username,target_id,target_username,reason)
 VALUES(?,?,?,?,?) RETURNING *`, record.ActorID, record.ActorUsername, record.TargetID, record.TargetUsername, record.Reason).Scan(&record).Error; err != nil {
			return err
		}
		if err := tx.Exec("INSERT INTO accounts_sessions(token,user_id,expires,impersonation_id) VALUES(?,?,?,?)", digest(raw), target.ID, time.Now().Add(min(ImpersonationLifetime, s.options.SessionLifetime)), record.ID).Error; err != nil {
			return err
		}
		return ImpersonationStarted.Emit(ctx, ImpersonationEvent{Impersonation: record, Tx: tx})
	})
	if err != nil {
		return "", Impersonation{}, err
	}
	return raw, record, nil
}

// EndImpersonation deletes an impersonation session and records its end.
// It is a no-op for an unknown token or a normal session.
func (s *Service) EndImpersonation(ctx context.Context, raw string) error {
	return database.Atomic(ctx, s.options.DB, func(tx *gorm.DB) error {
		var id *int64
		if err := tx.Raw("SELECT impersonation_id FROM accounts_sessions WHERE token=?", digest(raw)).Scan(&id).Error; err != nil {
			return err
		}
		if id == nil {
			return nil
		}
		return s.endImpersonations(ctx, tx, "id=?", *id)
	})
}

// deleteSessions deletes the account sessions matching where (a condition on
// accounts_sessions columns). It first ends the impersonations those sessions
// carry, emitting ImpersonationEnded, so the audit trail records an end for
// every way an impersonation session can end. Every statement that deletes
// sessions goes through it.
func deleteSessions(tx *gorm.DB, where string, args ...any) error {
	where = sessionSQL(tx, where)
	var ended []Impersonation
	if err := tx.Raw("UPDATE accounts_impersonations SET ended=CURRENT_TIMESTAMP WHERE ended IS NULL AND id IN (SELECT impersonation_id FROM accounts_sessions WHERE impersonation_id IS NOT NULL AND ("+where+")) RETURNING *", args...).Scan(&ended).Error; err != nil {
		return err
	}
	if err := tx.Exec("DELETE FROM accounts_sessions WHERE "+where, args...).Error; err != nil {
		return err
	}
	for _, record := range ended {
		if err := ImpersonationEnded.Emit(tx.Statement.Context, ImpersonationEvent{Impersonation: record, Tx: tx}); err != nil {
			return err
		}
	}
	return nil
}

// endOrphanedImpersonations ends impersonations whose session no longer
// exists, however it was removed (for example a cascade when a user is
// deleted). Cleanup runs it.
func endOrphanedImpersonations(tx *gorm.DB) error {
	var ended []Impersonation
	if err := tx.Raw("UPDATE accounts_impersonations SET ended=CURRENT_TIMESTAMP WHERE ended IS NULL AND NOT EXISTS (SELECT 1 FROM accounts_sessions s WHERE s.impersonation_id=accounts_impersonations.id) RETURNING *").Scan(&ended).Error; err != nil {
		return err
	}
	for _, record := range ended {
		if err := ImpersonationEnded.Emit(tx.Statement.Context, ImpersonationEvent{Impersonation: record, Tx: tx}); err != nil {
			return err
		}
	}
	return nil
}

// endImpersonations ends the open impersonations matching where, deleting
// their sessions and emitting ImpersonationEnded for each.
func (s *Service) endImpersonations(ctx context.Context, tx *gorm.DB, where string, args ...any) error {
	var ended []Impersonation
	if err := tx.Raw("UPDATE accounts_impersonations SET ended=CURRENT_TIMESTAMP WHERE ended IS NULL AND "+where+" RETURNING *", args...).Scan(&ended).Error; err != nil {
		return err
	}
	return finishImpersonations(ctx, tx, ended)
}

// A selected actor and target may share an impersonation. End it once,
// in the order in which the old per-user loop would first encounter it.
func endInactiveImpersonations(ctx context.Context, tx *gorm.DB, ids []int64) error {
	var ended []Impersonation
	if err := tx.Raw(`WITH ended AS (
 UPDATE accounts_impersonations SET ended=now()
 WHERE ended IS NULL AND (actor_id IN ? OR target_id IN ?) RETURNING *
 )
 SELECT * FROM ended ORDER BY LEAST(array_position(?::bigint[],actor_id),array_position(?::bigint[],target_id)),id`,
		ids, ids, pq.Array(ids), pq.Array(ids)).Scan(&ended).Error; err != nil {
		return err
	}
	return finishImpersonations(ctx, tx, ended)
}

func finishImpersonations(ctx context.Context, tx *gorm.DB, ended []Impersonation) error {
	if len(ended) == 0 {
		return nil
	}
	ids := make([]int64, len(ended))
	for i, record := range ended {
		ids[i] = record.ID
	}
	if err := tx.Exec("DELETE FROM accounts_sessions WHERE impersonation_id = ANY(?::bigint[])", pq.Array(ids)).Error; err != nil {
		return err
	}
	for _, record := range ended {
		if err := ImpersonationEnded.Emit(ctx, ImpersonationEvent{Impersonation: record, Tx: tx}); err != nil {
			return err
		}
	}
	return nil
}

// Impersonations returns the audit trail involving a user, as actor or
// target, newest first. Pass 0 for every user.
func (s *Service) Impersonations(ctx context.Context, userID int64, limit int) ([]Impersonation, error) {
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	q := s.options.DB.WithContext(ctx).Order("id DESC").Limit(limit)
	if userID != 0 {
		q = q.Where("actor_id=? OR target_id=?", userID, userID)
	}
	var out []Impersonation
	return out, q.Find(&out).Error
}

// ImpersonatorFromContext returns the superuser acting as the signed-in user
// during an impersonation session started with Browser.Impersonate.
func ImpersonatorFromContext(ctx context.Context) (User, bool) {
	u, ok := ctx.Value(actorKey{}).(User)
	return u, ok
}

type actorKey struct{}

// Impersonate switches the browser from the signed-in superuser to target,
// after Service.Impersonate allows it. The superuser's own session is kept
// server-side and restored by StopImpersonating; the cookie session and CSRF
// token rotate in both directions.
func (b *Browser) Impersonate(ctx context.Context, targetID int64, reason string) error {
	actor, ok := UserFromContext(ctx)
	if !ok {
		return ErrForbidden
	}
	if _, impersonating := ImpersonatorFromContext(ctx); impersonating {
		return ErrForbidden
	}
	actorRaw := b.sessions.GetString(ctx, browserTokenKey)
	if actorRaw == "" {
		return ErrForbidden
	}
	raw, record, err := b.service.Impersonate(ctx, actor.ID, targetID, reason)
	if err != nil {
		return err
	}
	if err := b.sessions.Login(ctx, record.TargetID); err != nil {
		_ = b.service.EndImpersonation(ctx, raw)
		return err
	}
	b.sessions.Put(ctx, browserTokenKey, raw)
	b.sessions.Put(ctx, browserActorKey, actorRaw)
	return nil
}

// StopImpersonating ends the impersonation session and signs the superuser
// back in with their own session. When that session is no longer valid the
// browser is signed out. It returns false when no impersonation was active.
func (b *Browser) StopImpersonating(ctx context.Context) (bool, error) {
	actorRaw := b.sessions.GetString(ctx, browserActorKey)
	if actorRaw == "" {
		return false, nil
	}
	if raw := b.sessions.GetString(ctx, browserTokenKey); raw != "" {
		if err := b.service.EndImpersonation(ctx, raw); err != nil {
			return true, err
		}
	}
	actor, err := b.service.Current(ctx, actorRaw)
	if err != nil {
		if !errors.Is(err, ErrCredentials) {
			return true, err
		}
		return true, b.sessions.Logout(ctx)
	}
	if err := b.sessions.Login(ctx, actor.ID); err != nil {
		return true, err
	}
	b.sessions.Put(ctx, browserTokenKey, actorRaw)
	return true, nil
}

// stopImpersonating ends an impersonation from the account page and returns
// the superuser to it.
func (b *Browser) stopImpersonating(options Pages, prefix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		_, err := b.StopImpersonating(r.Context())
		if err != nil {
			observability.Logger(r.Context(), options.Logger).Error("ending impersonation failed")
			http.Error(w, "Unable to stop impersonating", http.StatusServiceUnavailable)
			return
		}
		http.Redirect(w, r, prefix, http.StatusSeeOther)
	}
}
