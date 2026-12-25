package observability

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"
)

// Filter is called after credential redaction, before handler output. Filters
// must be concurrency-safe and must not retain or mutate records.
type Filter func(context.Context, slog.Record) bool

type HandlerConfig struct {
	Output    io.Writer
	Format    string
	Level     slog.Leveler
	AddSource bool
	Filters   []Filter
	// Handler supplies a custom slog handler instead of Output/Format.
	Handler slog.Handler
}
type LoggerConfig struct {
	Level    slog.Leveler
	Handlers []string
	Filters  []Filter
	// StopPropagation prevents records from reaching ancestor logger handlers.
	StopPropagation bool
}
type Config struct {
	// OnError observes output failures; it must not log through this same system.
	OnError  func(context.Context, error)
	Handlers map[string]HandlerConfig
	Root     LoggerConfig
	Loggers  map[string]LoggerConfig
}

type System struct {
	onError  func(context.Context, error)
	handlers map[string]slog.Handler
	root     LoggerConfig
	loggers  map[string]LoggerConfig
}

// NewLogging validates references without acquiring resources. Writers/handlers
// are owned by the caller and must remain open until requests have drained.
func NewLogging(c Config) (*System, error) {
	system := &System{onError: c.OnError, handlers: map[string]slog.Handler{}, loggers: map[string]LoggerConfig{}, root: cloneLogger(c.Root)}
	for name, config := range c.Handlers {
		if name == "" {
			return nil, fmt.Errorf("logging handler requires a name")
		}
		var handler slog.Handler
		if config.Handler != nil {
			if config.Output != nil || config.Format != "" {
				return nil, fmt.Errorf("logging handler %s mixes custom and built-in output", name)
			}
			handler = config.Handler
		} else {
			if config.Output == nil {
				return nil, fmt.Errorf("logging handler %s requires output", name)
			}
			options := &slog.HandlerOptions{Level: config.Level, AddSource: config.AddSource}
			switch config.Format {
			case "", "json":
				handler = slog.NewJSONHandler(config.Output, options)
			case "text":
				handler = slog.NewTextHandler(config.Output, options)
			default:
				return nil, fmt.Errorf("logging handler %s: format must be json or text", name)
			}
		}
		system.handlers[name] = &filteredHandler{next: handler, level: config.Level, filters: append([]Filter(nil), config.Filters...)}
	}
	for name, logger := range c.Loggers {
		if !validLoggerName(name) {
			return nil, fmt.Errorf("invalid logger name %q", name)
		}
		system.loggers[name] = cloneLogger(logger)
	}
	loggers := append([]LoggerConfig{system.root}, values(system.loggers)...)
	for _, logger := range loggers {
		for _, name := range logger.Handlers {
			if system.handlers[name] == nil {
				return nil, fmt.Errorf("unknown logging handler %q", name)
			}
		}
		for _, filter := range logger.Filters {
			if filter == nil {
				return nil, fmt.Errorf("nil logger filter")
			}
		}
	}
	for _, config := range c.Handlers {
		for _, filter := range config.Filters {
			if filter == nil {
				return nil, fmt.Errorf("nil handler filter")
			}
		}
	}
	return system, nil
}
func values(m map[string]LoggerConfig) []LoggerConfig {
	out := make([]LoggerConfig, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}
func cloneLogger(c LoggerConfig) LoggerConfig {
	c.Handlers = append([]string(nil), c.Handlers...)
	c.Filters = append([]Filter(nil), c.Filters...)
	return c
}
func validLoggerName(name string) bool {
	if name == "" || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".") || strings.Contains(name, "..") {
		return false
	}
	for _, c := range name {
		if c != '.' && c != '_' && c != '-' && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// Logger inherits configuration by dot-separated name. A name without an exact
// entry inherits the closest configured ancestor, then Root.
func (s *System) Logger(name string) *slog.Logger {
	chain := s.chain(name)
	var filters []Filter
	if len(chain) > 0 && len(chain[0].Filters) > 0 {
		filters = chain[0].Filters
	}
	var handlers []slog.Handler
	if len(chain) == 1 && len(chain[0].Handlers) <= 1 {
		for _, hName := range chain[0].Handlers {
			handlers = append(handlers, s.handlers[hName])
		}
	} else {
		seen := make(map[string]struct{}, 4)
		for _, c := range chain {
			for _, hName := range c.Handlers {
				if _, ok := seen[hName]; ok {
					continue
				}
				seen[hName] = struct{}{}
				handlers = append(handlers, s.handlers[hName])
			}
		}
	}
	return slog.New(&routeHandler{
		system:   s,
		name:     name,
		leveler:  s.effectiveLeveler(name),
		handlers: handlers,
		filters:  filters,
	})
}
func (s *System) Names() []string {
	names := make([]string, 0, len(s.loggers))
	for name := range s.loggers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
func (s *System) chain(name string) []LoggerConfig {
	var chain []LoggerConfig
	for name != "" {
		if c, ok := s.loggers[name]; ok {
			chain = append(chain, c)
			if c.StopPropagation {
				return chain
			}
		}
		i := strings.LastIndexByte(name, '.')
		if i < 0 {
			break
		}
		name = name[:i]
	}
	return append(chain, s.root)
}

type routeHandler struct {
	system   *System
	name     string
	leveler  slog.Leveler
	handlers []slog.Handler
	filters  []Filter
	attrs    []slog.Attr
	groups   []string
}

func (h *routeHandler) Enabled(ctx context.Context, level slog.Level) bool {
	min := slog.LevelInfo
	if h.leveler != nil {
		min = h.leveler.Level()
	}
	if level < min {
		return false
	}
	for _, handler := range h.handlers {
		if handler.Enabled(ctx, level) {
			return true
		}
	}
	return false
}
func (h *routeHandler) Handle(ctx context.Context, r slog.Record) error {
	r = withRecordAttrs(r, h.attrs, h.groups)
	r.AddAttrs(slog.String("logger", h.name))
	r = redactRecord(r)
	for _, filter := range h.filters {
		if !filter(ctx, r.Clone()) {
			return nil
		}
	}
	var result error
	if len(h.handlers) == 1 {
		handler := h.handlers[0]
		if handler.Enabled(ctx, r.Level) {
			result = handler.Handle(ctx, r)
		}
	} else {
		for _, handler := range h.handlers {
			if handler.Enabled(ctx, r.Level) {
				result = errors.Join(result, handler.Handle(ctx, r.Clone()))
			}
		}
	}
	if result != nil && h.system.onError != nil {
		h.system.onError(ctx, result)
	}
	return result
}
func (h *routeHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	copy := *h
	copy.attrs = append(append([]slog.Attr(nil), h.attrs...), groupAttrs(attrs, h.groups)...)
	return &copy
}
func (h *routeHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	copy := *h
	copy.groups = append(append([]string(nil), h.groups...), name)
	return &copy
}

type filteredHandler struct {
	next    slog.Handler
	level   slog.Leveler
	filters []Filter
}

func (h *filteredHandler) Enabled(ctx context.Context, l slog.Level) bool {
	if h.level != nil && l < h.level.Level() {
		return false
	}
	return h.next.Enabled(ctx, l)
}
func (h *filteredHandler) Handle(ctx context.Context, r slog.Record) error {
	for _, filter := range h.filters {
		if !filter(ctx, r.Clone()) {
			return nil
		}
	}
	return h.next.Handle(ctx, r)
}
func (h *filteredHandler) WithAttrs(a []slog.Attr) slog.Handler {
	copy := *h
	copy.next = h.next.WithAttrs(a)
	return &copy
}
func (h *filteredHandler) WithGroup(g string) slog.Handler {
	copy := *h
	copy.next = h.next.WithGroup(g)
	return &copy
}

func groupAttrs(attrs []slog.Attr, groups []string) []slog.Attr {
	result := append([]slog.Attr(nil), attrs...)
	for i := len(groups) - 1; i >= 0; i-- {
		result = []slog.Attr{{Key: groups[i], Value: slog.GroupValue(result...)}}
	}
	return result
}
func withRecordAttrs(r slog.Record, attrs []slog.Attr, groups []string) slog.Record {
	if len(attrs) == 0 && len(groups) == 0 {
		groupCount := 0
		r.Attrs(func(a slog.Attr) bool {
			if a.Value.Kind() == slog.KindGroup {
				groupCount++
				if groupCount >= 2 {
					return false
				}
			}
			return true
		})
		if groupCount < 2 {
			return r
		}
	}
	out := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)

	data := make([]slog.Attr, 0, r.NumAttrs())
	r.Attrs(func(a slog.Attr) bool { data = append(data, a); return true })
	if len(groups) > 0 {
		data = groupAttrs(data, groups)
	}
	var combined []slog.Attr
	if len(attrs) == 0 {
		combined = data
	} else {
		combined = make([]slog.Attr, 0, len(attrs)+len(data))
		combined = append(combined, attrs...)
		combined = append(combined, data...)
	}
	out.AddAttrs(mergeGroups(combined)...)
	return out
}
func sensitive(key string) bool {
	var buf [16]byte
	n := 0
	for i := 0; i < len(key); i++ {
		c := key[i]
		if c == '-' || c == '_' || c == '.' {
			continue
		}
		if c >= 0x80 {
			return false
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if n >= len(buf) {
			return false
		}
		buf[n] = c
		n++
	}
	if n < 5 || n > 15 {
		return false
	}
	switch string(buf[:n]) {
	case "password", "oldpassword", "newpassword", "confirmpassword", "passwordhash", "token", "csrftoken", "accesstoken", "refreshtoken", "authorization", "cookie", "setcookie", "secret", "apikey", "databaseurl", "smtppassword", "credentials":
		return true
	}
	return false
}
func redactAttr(a slog.Attr) slog.Attr {
	if sensitive(a.Key) {
		return slog.String(a.Key, "[REDACTED]")
	}
	a.Value = a.Value.Resolve()
	if a.Value.Kind() == slog.KindGroup {
		children := a.Value.Group()
		redacted := make([]slog.Attr, len(children))
		for i, child := range children {
			redacted[i] = redactAttr(child)
		}
		a.Value = slog.GroupValue(redacted...)
	}
	return a
}
func redactRecord(r slog.Record) slog.Record {
	needsRedact := false
	r.Attrs(func(a slog.Attr) bool {
		if sensitive(a.Key) || a.Value.Kind() == slog.KindGroup || a.Value.Kind() == slog.KindLogValuer {
			needsRedact = true
			return false
		}
		return true
	})
	if !needsRedact {
		return r
	}
	out := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	r.Attrs(func(a slog.Attr) bool { out.AddAttrs(redactAttr(a)); return true })
	return out
}

func mergeGroups(attrs []slog.Attr) []slog.Attr {
	groupCount := 0
	for _, a := range attrs {
		if a.Value.Kind() == slog.KindGroup {
			groupCount++
			if groupCount >= 2 {
				break
			}
		}
	}
	if groupCount < 2 {
		return attrs
	}
	out := make([]slog.Attr, 0, len(attrs))
	indices := make(map[string]int, groupCount)
	for _, a := range attrs {
		if a.Value.Kind() == slog.KindGroup {
			if i, ok := indices[a.Key]; ok {
				prior := out[i].Value.Group()
				merged := mergeGroups(append(append([]slog.Attr(nil), prior...), a.Value.Group()...))
				out[i].Value = slog.GroupValue(merged...)
				continue
			}
			indices[a.Key] = len(out)
		}
		out = append(out, a)
	}
	return out
}

// Output propagation and level inheritance are independent: stopping output at a
// child logger must not discard an ancestor's configured level.
func (s *System) effectiveLeveler(name string) slog.Leveler {
	for name != "" {
		if c, ok := s.loggers[name]; ok && c.Level != nil {
			return c.Level
		}
		i := strings.LastIndexByte(name, '.')
		if i < 0 {
			break
		}
		name = name[:i]
	}
	return s.root.Level
}
