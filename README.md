# Voicegate for Go

A queue has three open worker slots and 12 VezAPI credits available for outstanding speech jobs. Can the next three clips start together? A worker count alone cannot answer that question. Two short jobs might fit, while a single longer job could take the entire allowance.

Voicegate is a small Go library from VezAPI for limiting estimated credit holds across goroutines. It runs in one process, has no third-party dependencies and never sends your text anywhere.

## ElevenLabs API costs during a burst

Suppose an audio tour has an intro, a story and an exit cue. Here is what happens if the dispatcher offers all three in order, before any job finishes.

| Clip | Model | Characters | Estimate | Decision | Credits still available |
| --- | --- | ---: | ---: | --- | ---: |
| Intro | Turbo 2.5 | 11 | 6 | Start | 6 |
| Story | V4 Turbo | 1,000 | 5.6 | Start | 0.4 |
| Exit cue | Turbo 2.5 | 10 | 6 | Wait | 0.4 |

When the intro finishes, 6 credits of local capacity become available again. That leaves 6.4, so the exit cue can start. The three estimates add up to 17.6 credits. The maximum held at once is 11.6. A cap on simultaneous holds does **not** limit cumulative spending.

The [ElevenLabs pricing table on VezAPI](https://vezapi.com/models/elevenlabs/#pricing) lists the two rates used here. Turbo 2.5 reserves 6 credits per started block of 1,000 characters in each request, up to 5,000 characters. V4 Turbo reserves 5.6 per 1,000 proportionally, up to 10,000 characters. We checked these rates on December 18, 2026. They are fixed in this version. Compare them with the current rates before deployment. Actual settlement depends on reported usage.

## Try it locally

Use Go 1.22 or later. Install the module from a Go project.

```sh
go get github.com/Mr-ZhangBo/vezapi-voicegate@v0.1.0
```

```go
package main

import (
	"errors"
	"fmt"
	"strings"

	vg "github.com/Mr-ZhangBo/vezapi-voicegate"
)

func main() {
	gate, err := vg.New(12 * vg.Credit)
	if err != nil {
		panic(err)
	}
	intro, err := gate.TryHold("intro", vg.Turbo25, "Doors open.")
	if err != nil {
		panic(err)
	}
	story, err := gate.TryHold("story", vg.V4Turbo, strings.Repeat("a", 1000))
	if err != nil {
		panic(err)
	}

	fmt.Println(gate.Snapshot().Available) // 0.4
	_, err = gate.TryHold("exit", vg.Turbo25, "Exit left.")
	fmt.Println(errors.Is(err, vg.ErrBusy)) // true

	// Simulate a confirmed completion and a duplicate notification.
	fmt.Println(intro.Release(), intro.Release()) // true false
	exit, err := gate.TryHold("exit", vg.Turbo25, "Exit left.")
	if err != nil {
		panic(err)
	}
	fmt.Println(gate.Snapshot().Held) // 11.6
	story.Release()
	exit.Release()
}
```

## Wire the gate into a dispatcher

1. Share one gate across the workers for a given budget. Pass a unique local job key, the model and the exact single-voice `input.text` to `TryHold`. It counts Unicode code points, including whitespace and audio tags. For a quote alone, call `Estimate`. One `Credit` equals 1,000,000 integer units.
2. On success, retain the ticket with the local job. Supply that same model and text plus a supported `input.voice` in the authenticated server-side `POST /api/v1/jobs/createTask` request. Keep credentials on the server. Never submit the estimate as a charge.
3. Check both HTTP and API status and store `data.taskId` durably. Poll `GET /api/v1/jobs/recordInfo?taskId=YOUR_TASK_ID` or reconcile the callback. On success, decode the JSON string in `data.resultJson` to read `resultUrls`.
4. Release the original ticket once the job reaches a confirmed terminal state or the request is definitively rejected. A polling timeout leaves the outcome uncertain. Keep the hold and check the existing task before creating anything else. Do not defer release to the end of the HTTP submission call.

| Result | Dispatcher action |
| --- | --- |
| `ErrBusy` | Leave this job in the queue until capacity changes. |
| `ErrTooLarge` | The job cannot fit even on an idle gate. Review its length and budget. |
| `ErrActive` | An outstanding ticket already uses this key. Reconcile the existing task. |
| `ErrInvalidText`, `ErrModel`, `ErrInvalidKey`, `ErrInvalidLimit` | Correct the input or configuration before trying again. |

The gate stores the local key and amount without retaining the script. Use opaque keys. A late release on an old ticket cannot release a later ticket with the same key. The library does not keep a permanent history, validate voices, support dialogue inputs or coordinate across processes. After restarting a worker, reconcile outstanding tasks before resuming submissions. Use a separate durable ledger for actual charges and a shared coordinator for multi-process limits.

Run `go test ./...` from a checkout. Tests and examples use synthetic text and simulated completions. No speech is generated.
