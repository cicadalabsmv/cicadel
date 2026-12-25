package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cicadalabsmv/cicadel/pkg/fields"
	"github.com/cicadalabsmv/cicadel/pkg/response"
	"github.com/cicadalabsmv/cicadel/pkg/ui"
	"gorm.io/gorm"
)

// Log pagination.
const (
	// LogPerPage is the number of entries on a history or log page.
	LogPerPage = 50
	// MaxLogLimit bounds LogQuery.Limit.
	MaxLogLimit = 1000
	// BeforeParam carries the entry ID that an "older entries" page starts
	// below. Keyset pages stay stable while new entries are recorded.
	BeforeParam = "before"
)

// Log is the first-party admin log. It stores every admin change in the
// admin_log table created by the admin app's migrations (see Descriptor),
// in the transaction that makes the change. Entries keep the actor's name and
// the object's label, so they stay readable after either is deleted.
type Log struct {
	// Actor returns the person making the request's change. A change without
	// an actor is refused: Record returns an error, which rolls it back.
	Actor func(*http.Request) (Member, bool)
}

// Entry is one recorded admin change.
type Entry struct {
	ID int64
	// Time is the start of the transaction that made the change.
	Time time.Time
	// Actor made the change; Actor.Impersonator is set when a superuser made
	// it while impersonating Actor.
	Actor Member
	// Slug and Key identify the changed object.
	Slug string
	Key  int64
	// Label described the object when it changed (Config.Label).
	Label string
	// Action and BulkAction are the Change's.
	Action     Action
	BulkAction string
	// Fields are the Change's: the changed fields, or nil for deletes and
	// bulk actions.
	Fields []string
}

// LogQuery selects log entries, newest first.
type LogQuery struct {
	// Slugs limits entries to these models. Nil means every model; an empty,
	// non-nil slice selects nothing.
	Slugs []string
	// Key limits entries to one object of the models in Slugs.
	Key int64
	// ActorID limits entries to one actor.
	ActorID int64
	// Before limits entries to IDs below it, for the next keyset page.
	Before int64
	// Limit is the maximum number of entries, from 1 to MaxLogLimit. Default
	// LogPerPage.
	Limit int
}

// logRow is the admin_log model; its migrations are generated from it.
type logRow struct {
	ID             int64     `gorm:"primaryKey;index:admin_log_object,priority:3;index:admin_log_actor,priority:2"`
	Created        time.Time `gorm:"not null;default:now()"`
	ActorID        int64     `gorm:"not null;index:admin_log_actor,priority:1"`
	Actor          string    `gorm:"not null"`
	ImpersonatorID *int64
	Impersonator   string            `gorm:"not null"`
	Slug           string            `gorm:"not null;index:admin_log_object,priority:1"`
	ObjectKey      int64             `gorm:"not null;index:admin_log_object,priority:2"`
	Label          string            `gorm:"not null"`
	Action         string            `gorm:"not null"`
	BulkAction     string            `gorm:"not null"`
	Fields         *fields.TextArray `gorm:"type:text[]"`
}

func (logRow) TableName() string { return "admin_log" }

// MaxActorRunes bounds the stored actor and impersonator names.
const MaxActorRunes = 150

func clip(s string, n int) string {
	s = strings.ToValidUTF8(s, "�")
	if utf8.RuneCountInString(s) > n {
		s = string([]rune(s)[:n])
	}
	return s
}

// Record stores change in tx. Use it as Config.Record, or call it from a
// Record function that also does other work.
func (l *Log) Record(r *http.Request, tx *gorm.DB, change Change) error {
	if l == nil || l.Actor == nil {
		return errors.New("admin log requires an Actor function")
	}
	actor, ok := l.Actor(r)
	if !ok || actor.ID == 0 {
		return errors.New("admin log: the request has no actor")
	}
	if !slugPattern.MatchString(change.Slug) || change.Action == "" {
		return fmt.Errorf("admin log: invalid change %q/%q", change.Slug, change.Action)
	}
	row := logRow{ActorID: actor.ID, Actor: clip(actor.Name, MaxActorRunes), Slug: change.Slug, ObjectKey: change.Key, Label: clip(change.Label, MaxLabelRunes), Action: string(change.Action), BulkAction: change.BulkAction}
	if actor.ImpersonatorID != 0 {
		id := actor.ImpersonatorID
		row.ImpersonatorID, row.Impersonator = &id, clip(actor.Impersonator, MaxActorRunes)
	}
	if change.Fields != nil {
		changed := fields.TextArray(slices.Clone(change.Fields))
		row.Fields = &changed
	}
	return tx.WithContext(r.Context()).Omit("ID", "Created").Create(&row).Error
}

func (l *Log) recordBatch(r *http.Request, tx *gorm.DB, changes []Change) error {
	if len(changes) == 0 {
		return nil
	}
	if l == nil || l.Actor == nil {
		return errors.New("admin log requires an Actor function")
	}
	actor, ok := l.Actor(r)
	if !ok || actor.ID == 0 {
		return errors.New("admin log: the request has no actor")
	}
	actorName := clip(actor.Name, MaxActorRunes)
	var impID *int64
	var impName string
	if actor.ImpersonatorID != 0 {
		id := actor.ImpersonatorID
		impID = &id
		impName = clip(actor.Impersonator, MaxActorRunes)
	}
	rows := make([]logRow, len(changes))
	for i, change := range changes {
		if !slugPattern.MatchString(change.Slug) || change.Action == "" {
			return fmt.Errorf("admin log: invalid change %q/%q", change.Slug, change.Action)
		}
		row := logRow{
			ActorID:        actor.ID,
			Actor:          actorName,
			ImpersonatorID: impID,
			Impersonator:   impName,
			Slug:           change.Slug,
			ObjectKey:      change.Key,
			Label:          clip(change.Label, MaxLabelRunes),
			Action:         string(change.Action),
			BulkAction:     change.BulkAction,
		}
		if change.Fields != nil {
			changed := fields.TextArray(slices.Clone(change.Fields))
			row.Fields = &changed
		}
		rows[i] = row
	}
	return tx.WithContext(r.Context()).Omit("ID", "Created").Create(&rows).Error
}

// Entries returns the entries q selects, newest first.
func (l *Log) Entries(ctx context.Context, db *gorm.DB, q LogQuery) ([]Entry, error) {
	if q.Limit == 0 {
		q.Limit = LogPerPage
	}
	if q.Limit < 1 || q.Limit > MaxLogLimit || q.Before < 0 || q.Key < 0 || q.ActorID < 0 {
		return nil, errors.New("admin log: invalid query")
	}
	if q.Slugs != nil && len(q.Slugs) == 0 {
		return []Entry{}, nil
	}
	query := db.WithContext(ctx).Model(&logRow{})
	if q.Slugs != nil {
		query = query.Where("slug IN ?", q.Slugs)
	}
	if q.Key != 0 {
		query = query.Where("object_key = ?", q.Key)
	}
	if q.ActorID != 0 {
		query = query.Where("actor_id = ?", q.ActorID)
	}
	if q.Before != 0 {
		query = query.Where("id < ?", q.Before)
	}
	var rows []logRow
	if err := query.Order("id DESC").Limit(q.Limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	entries := make([]Entry, len(rows))
	for i, row := range rows {
		e := Entry{ID: row.ID, Time: row.Created, Actor: Member{ID: row.ActorID, Name: row.Actor, Impersonator: row.Impersonator}, Slug: row.Slug, Key: row.ObjectKey, Label: row.Label, Action: Action(row.Action), BulkAction: row.BulkAction}
		if row.ImpersonatorID != nil {
			e.Actor.ImpersonatorID = *row.ImpersonatorID
		}
		if row.Fields != nil {
			e.Fields = append([]string{}, *row.Fields...)
		}
		entries[i] = e
	}
	return entries, nil
}

// entryView is one rendered log row.
type entryView struct {
	Time, Actor, Action, Model, Label, URL, Fields string
}

type logPage struct {
	Title, Index, Back, Older string
	Entries                   []entryView
	// Models shows the model column on the site log.
	Models bool
}

// before parses BeforeParam; a malformed value is a bad request.
func before(r *http.Request) (int64, bool) {
	values, ok := r.URL.Query()[BeforeParam]
	if !ok {
		return 0, true
	}
	if len(values) != 1 {
		return 0, false
	}
	n, err := strconv.ParseInt(values[0], 10, 64)
	return n, err == nil && n > 0
}

// describeAction is the readable action of an entry.
func describeAction(e Entry) string {
	switch {
	case e.BulkAction != "":
		return string(e.Action) + " (" + e.BulkAction + ")"
	case e.Action == Create:
		return "Created"
	case e.Action == Update:
		return "Changed"
	case e.Action == Delete:
		return "Deleted"
	}
	return string(e.Action)
}

// views renders entries; titles names each slug's model, and objectURL links
// an entry to its object or returns "".
func views(entries []Entry, titles map[string]string, objectURL func(Entry) string) []entryView {
	out := make([]entryView, len(entries))
	for i, e := range entries {
		actor := e.Actor.Name
		if e.Actor.Impersonator != "" {
			actor += " (by " + e.Actor.Impersonator + ")"
		}
		v := entryView{Time: e.Time.UTC().Format("2006-01-02 15:04:05 UTC"), Actor: actor, Action: describeAction(e), Model: titles[e.Slug], Label: e.Label}
		if v.Model == "" {
			v.Model = e.Slug
		}
		if v.Label == "" {
			v.Label = "#" + strconv.FormatInt(e.Key, 10)
		}
		if len(e.Fields) > 0 {
			v.Fields = strings.Join(e.Fields, ", ")
		}
		if objectURL != nil {
			v.URL = objectURL(e)
		}
		out[i] = v
	}
	return out
}

// olderURL links to the page after entries when it is full.
func olderURL(entries []Entry, limit int) string {
	if len(entries) < limit {
		return ""
	}
	return "?" + BeforeParam + "=" + strconv.FormatInt(entries[len(entries)-1].ID, 10)
}

func renderLog(w http.ResponseWriter, r *http.Request, p logPage) {
	if err := (ui.Renderer{}).HTML(r.Context(), w, 200, ui.Fragment(adminLog(p))); err != nil && !ui.Committed(err) {
		response.Error(w, 500)
	}
}

// historyHandler serves an object's history to requests that may view it.
func historyHandler[T any](c Config[T], base string, query func(*http.Request, *gorm.DB) *gorm.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		key, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || key <= 0 {
			response.Error(w, 404)
			return
		}
		older, ok := before(r)
		if !ok {
			response.Error(w, 400)
			return
		}
		q := query(r, c.DB)
		if q == nil {
			response.Error(w, 500)
			return
		}
		obj := new(T)
		if err := q.First(obj, key).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				response.Error(w, 404)
			} else {
				response.Error(w, 500)
			}
			return
		}
		if !c.Authorize(r, View, obj) {
			response.Error(w, 403)
			return
		}
		entries, err := c.History.Entries(r.Context(), c.DB, LogQuery{Slugs: []string{c.Slug}, Key: key, Before: older})
		if err != nil {
			response.Error(w, 500)
			return
		}
		id := strconv.FormatInt(key, 10)
		renderLog(w, r, logPage{Title: "History: " + c.Title + " " + id, Index: c.index, Back: base + "/" + id, Older: olderURL(entries, LogPerPage), Entries: views(entries, map[string]string{c.Slug: c.Title}, nil)})
	}
}
