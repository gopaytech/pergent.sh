package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
)

// termEngine is the part of the engine that begins and ends a term
// (engine.Engine).
type termEngine interface {
	StartTerm(ctx context.Context)
	EndTerm()
}

// leadWith returns what this pod does while it leads, for lease.Elector.Run:
// eng starts its term, then loops run side by side until ctx is done, then eng
// ends its term. It runs once per term, so a pod that leads again starts every
// loop again.
func leadWith(eng termEngine, loops ...func(context.Context)) func(context.Context) {
	run := together(loops...)
	return func(ctx context.Context) {
		// Before any loop claims something: StartTerm puts back every claim it
		// finds.
		eng.StartTerm(ctx)
		run(ctx)
		// After the last loop, which could start one more actor. The elector
		// releases the lease when this returns.
		eng.EndTerm()
	}
}

// holderName is the name this process holds the lease under. The hostname is
// the pod's name, so the row says which pod leads. The random part tells a
// process from the one before it in the same pod, which may have crashed with
// the lease.
func holderName() string {
	host, err := os.Hostname()
	if err != nil {
		host = "unknown"
	}
	id := make([]byte, 4)
	_, _ = rand.Read(id) // never fails
	return host + "-" + hex.EncodeToString(id)
}
