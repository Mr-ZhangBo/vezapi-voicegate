// Package voicegate limits the estimated VezAPI credits occupied by concurrent
// single-voice ElevenLabs jobs in one process. It has no network or wallet access.
// Use a separate Gate for each independent budget. Release a hold only after
// reconciling the corresponding task.
package voicegate

import (
	"errors"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// Amount is an integer count of millionths of a VezAPI credit.
type Amount int64

// Credit represents one whole credit.
const Credit Amount = 1_000_000

// String returns a decimal credit value without rounding.
func (a Amount) String() string {
	s := strconv.FormatInt(int64(a), 10)
	sign := ""
	if a < 0 {
		sign, s = "-", s[1:]
	}
	if len(s) < 7 {
		s = strings.Repeat("0", 7-len(s)) + s
	}
	i := len(s) - 6
	fraction := strings.TrimRight(s[i:], "0")
	if fraction == "" {
		return sign + s[:i]
	}
	return sign + s[:i] + "." + fraction
}

// Model names the single-voice operation to estimate.
type Model string

const (
	// Turbo25 rounds each request up to a whole block of 1,000 characters.
	Turbo25 Model = "elevenlabs/text-to-speech-turbo-2-5"
	// V4Turbo charges proportionally for the characters in the supplied text.
	V4Turbo Model = "elevenlabs/text-to-speech-v4-turbo"
)

var (
	// ErrInvalidLimit means the gate was not initialized with a positive limit.
	ErrInvalidLimit = errors.New("voicegate: positive limit required")
	// ErrInvalidKey means the caller did not supply a nonblank local job key.
	ErrInvalidKey = errors.New("voicegate: missing job key")
	// ErrInvalidText means input.text is empty, invalid UTF-8 or too long.
	ErrInvalidText = errors.New("voicegate: invalid or oversized speech text")
	// ErrModel means the requested operation has no supported rate here.
	ErrModel = errors.New("voicegate: unsupported model")
	// ErrActive means a job with this key still has an outstanding hold.
	ErrActive = errors.New("voicegate: job already active")
	// ErrTooLarge means the job exceeds the full limit even on an idle gate.
	ErrTooLarge = errors.New("voicegate: estimate exceeds the entire limit")
	// ErrBusy means the job fits by itself but would exceed the available amount.
	ErrBusy = errors.New("voicegate: insufficient capacity right now")
)

// Estimate counts Unicode code points in the final input.text, including
// whitespace and audio tags. It does not validate a voice or perform synthesis.
// The reference rates were checked on December 18, 2026.
func Estimate(model Model, text string) (Amount, error) {
	var max int
	switch model {
	case Turbo25:
		max = 5000
	case V4Turbo:
		max = 10000
	default:
		return 0, ErrModel
	}
	if text == "" || len(text) > max*utf8.UTFMax || !utf8.ValidString(text) {
		return 0, ErrInvalidText
	}
	n := utf8.RuneCountInString(text)
	if n > max {
		return 0, ErrInvalidText
	}
	if model == Turbo25 {
		return Amount((n+999)/1000) * 6 * Credit, nil
	}
	return Amount(n) * 5600, nil
}

// Gate shares one in-memory limit across goroutines. Copies refer to the same
// budget. Create a gate with New. There is no queue or automatic retry.
type Gate struct{ state *budget }

type budget struct {
	mu          sync.Mutex
	limit, used Amount
	active      map[string]*hold
}

type hold struct {
	owner  *budget
	key    string
	amount Amount
}

// Ticket identifies one specific hold, even if a job key is reused later.
// Copies can be safely released from different goroutines.
type Ticket struct{ h *hold }

// New creates an empty gate with a positive credit limit.
func New(limit Amount) (Gate, error) {
	if limit <= 0 {
		return Gate{}, ErrInvalidLimit
	}
	return Gate{state: &budget{limit: limit, active: make(map[string]*hold)}}, nil
}

// TryHold estimates a request and atomically admits it if it fits.
// Use an opaque local key. The gate retains the key but never the speech text.
// Duplicate detection lasts only until release. Persist task IDs separately.
func (g Gate) TryHold(key string, model Model, text string) (Ticket, error) {
	b := g.state
	if b == nil {
		return Ticket{}, ErrInvalidLimit
	}
	if strings.TrimSpace(key) == "" {
		return Ticket{}, ErrInvalidKey
	}
	amount, err := Estimate(model, text)
	if err != nil {
		return Ticket{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active[key] != nil {
		return Ticket{}, ErrActive
	}
	if amount > b.limit {
		return Ticket{}, ErrTooLarge
	}
	if amount > b.limit-b.used {
		return Ticket{}, ErrBusy
	}
	h := &hold{owner: b, key: strings.Clone(key), amount: amount}
	b.active[h.key] = h
	b.used += amount
	return Ticket{h: h}, nil
}

// Amount returns the original estimate, or zero for an empty ticket.
func (t Ticket) Amount() Amount {
	if t.h == nil {
		return 0
	}
	return t.h.amount
}

// Release returns true only when this call released the original hold.
// It never cancels a request or changes any balance at VezAPI.
func (t Ticket) Release() bool {
	h := t.h
	if h == nil {
		return false
	}
	b := h.owner
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active[h.key] != h {
		return false
	}
	delete(b.active, h.key)
	b.used -= h.amount
	return true
}

// Snapshot is a consistent point-in-time view of a gate.
type Snapshot struct {
	Limit     Amount
	Held      Amount
	Available Amount
	Active    int
}

// Snapshot reads current usage. Only TryHold can reserve capacity.
func (g Gate) Snapshot() Snapshot {
	b := g.state
	if b == nil {
		return Snapshot{}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return Snapshot{Limit: b.limit, Held: b.used, Available: b.limit - b.used, Active: len(b.active)}
}
