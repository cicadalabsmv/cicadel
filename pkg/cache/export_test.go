package cache

import "time"

// SetMemoryBackendClockForTest overrides the clock used by b for deterministic
// expiry testing in external test packages.
func SetMemoryBackendClockForTest(b *MemoryBackend, now func() time.Time) {
	b.memory.now = now
}
