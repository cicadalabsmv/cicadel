package image

import (
	"bytes"
	"errors"
	stdimage "image"
	"image/png"
	"testing"
	"testing/synctest"
)

func TestDecodeBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var buf bytes.Buffer
		if err := png.Encode(&buf, stdimage.NewRGBA(stdimage.Rect(0, 0, 3, 2))); err != nil {
			t.Fatal(err)
		}
		// Five pixels remain. All three six-pixel decode paths must block,
		// while a smaller image must still fit before any waiters queue.
		if !decodeBudget.TryAcquire(DefaultMaxPixels - 5) {
			t.Fatal("budget already in use")
		}
		var small bytes.Buffer
		if err := png.Encode(&small, stdimage.NewRGBA(stdimage.Rect(0, 0, 1, 5))); err != nil {
			t.Fatal(err)
		}
		if _, err := ValidateBytes(small.Bytes(), Policy{}); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 3)
		go func() { _, err := Validate(bytes.NewReader(buf.Bytes()), Policy{}); done <- err }()
		go func() { _, err := Validate(bytes.NewBuffer(buf.Bytes()), Policy{}); done <- err }()
		go func() { _, err := ValidateBytes(buf.Bytes(), Policy{}); done <- err }()
		synctest.Wait()
		if len(done) != 0 {
			t.Error("decode exceeded remaining budget")
		}
		decodeBudget.Release(DefaultMaxPixels - 5)
		for range 3 {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		// A policy may admit more pixels than the shared budget. The decoder
		// must be able to acquire the whole budget and release it on failure.
		if err := decodePixels(bytes.NewReader(nil), stdimage.Config{Width: 5001, Height: 5000}, "png"); !errors.Is(err, ErrCorrupt) {
			t.Fatal(err)
		}
		if !decodeBudget.TryAcquire(DefaultMaxPixels) {
			t.Fatal("decode leaked budget")
		}
		decodeBudget.Release(DefaultMaxPixels)
	})
}
