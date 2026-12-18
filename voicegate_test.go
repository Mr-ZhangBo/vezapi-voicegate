package voicegate_test

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	vg "github.com/Mr-ZhangBo/vezapi-voicegate"
)

func ExampleGate() {
	gate, err := vg.New(12 * vg.Credit)
	if err != nil {
		panic(err)
	}
	a, err := gate.TryHold("intro", vg.Turbo25, "Doors open.")
	if err != nil {
		panic(err)
	}
	b, err := gate.TryHold("story", vg.V4Turbo, strings.Repeat("a", 1000))
	if err != nil {
		panic(err)
	}

	fmt.Println(a.Amount(), b.Amount(), gate.Snapshot().Available)
	_, err = gate.TryHold("exit", vg.Turbo25, "Exit left.")
	fmt.Println(errors.Is(err, vg.ErrBusy))

	// Simulate confirmed completion of the intro, followed by a late duplicate.
	fmt.Println(a.Release(), a.Release())
	c, err := gate.TryHold("exit", vg.Turbo25, "Exit left.")
	if err != nil {
		panic(err)
	}
	fmt.Println(c.Amount(), gate.Snapshot().Active)
	b.Release()
	c.Release()
	// Output:
	// 6 5.6 0.4
	// true
	// true false
	// 6 2
}

func TestRates(t *testing.T) {
	for _, c := range []struct {
		model vg.Model
		text  string
		want  vg.Amount
	}{
		{vg.Turbo25, "a", 6 * vg.Credit},
		{vg.Turbo25, strings.Repeat("𠮷", 1000), 6 * vg.Credit},
		{vg.Turbo25, strings.Repeat("a", 1001), 12 * vg.Credit},
		{vg.Turbo25, strings.Repeat("a", 5000), 30 * vg.Credit},
		{vg.V4Turbo, "[sighs] 好", 50400},
		{vg.V4Turbo, " e\u0301 🎧 ", 33600},
		{vg.V4Turbo, strings.Repeat("a", 1001), 5605600},
		{vg.V4Turbo, strings.Repeat("🎧", 10000), 56 * vg.Credit},
	} {
		got, err := vg.Estimate(c.model, c.text)
		if err != nil || got != c.want {
			t.Fatalf("%s: got %v, %v; want %v", c.model, got, err, c.want)
		}
	}
}

func TestDecimalStrings(t *testing.T) {
	for a, s := range map[vg.Amount]string{0: "0", 1: "0.000001", 5600: "0.0056", -1000001: "-1.000001", 1<<63 - 1: "9223372036854.775807", -1 << 63: "-9223372036854.775808"} {
		if a.String() != s {
			t.Errorf("amount %d, want %s", int64(a), s)
		}
	}
}

func TestRejectWithoutHolding(t *testing.T) {
	for _, limit := range []vg.Amount{-1, 0} {
		if _, err := vg.New(limit); err != vg.ErrInvalidLimit {
			t.Fatal(err)
		}
	}
	var zero vg.Gate
	if _, err := zero.TryHold("x", vg.Turbo25, "A"); err != vg.ErrInvalidLimit {
		t.Fatal(err)
	}
	if zero.Snapshot() != (vg.Snapshot{}) {
		t.Fatal("nonempty zero value")
	}
	g, _ := vg.New(6 * vg.Credit)
	for _, c := range []struct {
		key   string
		model vg.Model
		text  string
		want  error
	}{
		{"  ", vg.Turbo25, "a", vg.ErrInvalidKey},
		{"a", "other", "a", vg.ErrModel},
		{"a", vg.V4Turbo, "", vg.ErrInvalidText},
		{"a", vg.Turbo25, "\xff", vg.ErrInvalidText},
		{"a", vg.Turbo25, strings.Repeat("a", 5001), vg.ErrInvalidText},
		{"a", vg.V4Turbo, strings.Repeat("🎧", 10001), vg.ErrInvalidText},
		{"a", vg.Turbo25, strings.Repeat("a", 1001), vg.ErrTooLarge},
	} {
		ticket, err := g.TryHold(c.key, c.model, c.text)
		if err != c.want || ticket.Amount() != 0 || ticket.Release() {
			t.Fatalf("unexpected rejection: %v", err)
		}
	}
	if g.Snapshot() != (vg.Snapshot{Limit: 6 * vg.Credit, Available: 6 * vg.Credit}) {
		t.Fatal("budget changed after rejection")
	}
}

func TestOldCallbackAfterKeyReuse(t *testing.T) {
	g, _ := vg.New(6 * vg.Credit)
	copyOfGate := g
	a, err := g.TryHold("clip", vg.Turbo25, "A")
	if err != nil {
		t.Fatal(err)
	}
	stale := a
	if _, err := copyOfGate.TryHold("clip", vg.Turbo25, "B"); err != vg.ErrActive {
		t.Fatal(err)
	}
	if !a.Release() {
		t.Fatal("first release failed")
	}
	b, err := g.TryHold("clip", vg.Turbo25, "B")
	if err != nil {
		t.Fatal(err)
	}
	if stale.Release() || g.Snapshot().Held != 6*vg.Credit {
		t.Fatal("late callback released a different job")
	}
	if !b.Release() || g.Snapshot().Active != 0 {
		t.Fatal("second hold leaked")
	}
}

func TestConcurrentAdmission(t *testing.T) {
	g, _ := vg.New(30 * vg.Credit)
	start := make(chan struct{})
	tickets := make(chan vg.Ticket, 128)
	var workers sync.WaitGroup
	for i := 0; i < 128; i++ {
		workers.Add(1)
		go func(id int) {
			defer workers.Done()
			<-start
			ticket, err := g.TryHold(strconv.Itoa(id), vg.Turbo25, "Hello")
			if err == nil {
				tickets <- ticket
			} else if err != vg.ErrBusy {
				t.Error(err)
			}
		}(i)
	}
	close(start)
	workers.Wait()
	close(tickets)
	if len(tickets) != 5 || g.Snapshot() != (vg.Snapshot{Limit: 30 * vg.Credit, Held: 30 * vg.Credit, Active: 5}) {
		t.Fatal(g.Snapshot())
	}
	var released atomic.Int32
	for ticket := range tickets {
		for i := 0; i < 16; i++ {
			workers.Add(1)
			go func(tk vg.Ticket) {
				defer workers.Done()
				if tk.Release() {
					released.Add(1)
				}
			}(ticket)
		}
	}
	workers.Wait()
	if released.Load() != 5 || g.Snapshot().Available != 30*vg.Credit || g.Snapshot().Active != 0 {
		t.Fatal(g.Snapshot())
	}
}

func TestDuplicateKeyConcurrent(t *testing.T) {
	g, _ := vg.New(900 * vg.Credit)
	var workers sync.WaitGroup
	var success atomic.Int32
	for i := 0; i < 128; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			if _, err := g.TryHold("one", vg.V4Turbo, "a"); err == nil {
				success.Add(1)
			} else if err != vg.ErrActive {
				t.Error(err)
			}
		}()
	}
	workers.Wait()
	if success.Load() != 1 || g.Snapshot().Held != 5600 {
		t.Fatal(g.Snapshot())
	}
}
