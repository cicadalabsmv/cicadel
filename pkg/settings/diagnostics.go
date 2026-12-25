package settings

import (
	"fmt"
	"log/slog"
)

// String and GoString redact the connection strings in ordinary formatted logs.
// Explicitly logging DatabaseURL bypasses this protection and is forbidden.
func (s Settings) String() string {
	type plain Settings
	safe := plain(s)
	if safe.DatabaseURL != "" {
		safe.DatabaseURL = "[REDACTED]"
	}
	if safe.CacheURL != "" {
		safe.CacheURL = "[REDACTED]"
	}
	return fmt.Sprintf("%+v", safe)
}
func (s Settings) GoString() string     { return s.String() }
func (s Settings) LogValue() slog.Value { return slog.StringValue(s.String()) }
