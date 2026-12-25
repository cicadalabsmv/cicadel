package accounts

import (
	"runtime"
	"testing"
	"time"
)

func BenchmarkPasswordVerify(b *testing.B) {
	argon, err := Argon2idHasher(0, 0, 0)
	if err != nil {
		b.Fatal(err)
	}
	hash, err := argon.Hash(ownerPassword)
	if err != nil {
		b.Fatal(err)
	}
	b.Run("RawArgon2id", func(b *testing.B) {
		for b.Loop() {
			if !argon.Verify(hash, ownerPassword) {
				b.Fatal("verification failed")
			}
		}
	})
	for _, tc := range []struct {
		name    string
		hashers []PasswordHasher
	}{
		{"HybridCost12", nil},
		{"Argon2idOnly", []PasswordHasher{argon}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			s := &Service{options: Options{PreferredHasher: "argon2id", Hashers: tc.hashers}, passwordSlots: make(chan struct{}, 4)}
			for _, h := range s.hashers() {
				dummy, err := h.Hash("cicadel-dummy-password")
				if err != nil {
					b.Fatal(err)
				}
				s.dummyHashes = append(s.dummyHashes, dummy)
			}
			for b.Loop() {
				if upgrade, err := s.verify(b.Context(), hash, ownerPassword); err != nil || upgrade {
					b.Fatalf("upgrade=%t, err=%v", upgrade, err)
				}
			}
		})
	}
}

// Each operation releases 32 simultaneous verifications of the same hash.
// The unbounded baseline calls the hasher directly, without service admission.
// HeapInuse includes garbage awaiting collection, so peaks vary with GC.
func BenchmarkArgon2idBurst32(b *testing.B) {
	const burst = 32
	argon, err := Argon2idHasher(0, 0, 0)
	if err != nil {
		b.Fatal(err)
	}
	hash, err := argon.Hash(ownerPassword)
	if err != nil {
		b.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		limit int
	}{
		{"Unbounded", 0},
		{"Bounded4", 4},
	} {
		b.Run(tc.name, func(b *testing.B) {
			s := &Service{options: Options{Hashers: []PasswordHasher{argon}}, passwordSlots: make(chan struct{}, tc.limit)}
			var peak uint64
			var stats runtime.MemStats
			for b.Loop() {
				b.StopTimer()
				runtime.GC()
				start := make(chan struct{})
				done := make(chan bool, burst)
				for range burst {
					go func() {
						<-start
						if tc.limit == 0 {
							done <- argon.Verify(hash, ownerPassword)
							return
						}
						_, err := s.verify(b.Context(), hash, ownerPassword)
						done <- err == nil
					}()
				}
				ticker := time.NewTicker(2 * time.Millisecond)
				b.StartTimer()
				close(start)
				for remaining := burst; remaining > 0; {
					select {
					case ok := <-done:
						if !ok {
							b.Fatal("verification failed")
						}
						remaining--
					case <-ticker.C:
						runtime.ReadMemStats(&stats)
						peak = max(peak, stats.HeapInuse)
					}
				}
				ticker.Stop()
			}
			b.ReportMetric(float64(peak)/(1<<20), "MiB-peak-HeapInuse")
			b.ReportMetric(float64(b.N*burst)/b.Elapsed().Seconds(), "verifies/s")
		})
	}
}
