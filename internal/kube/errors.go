package kube

import "errors"

// ErrAlreadyExists is what a Launch returns when a Job of that name is
// already there: a leftover of an earlier attempt. Callers test for it with
// errors.Is, so they need not know which backend started the Job.
var ErrAlreadyExists = errors.New("already exists")

// ErrNoCapacity is what a Launch returns when the backend has no room for the
// run now. Nothing of the run is left, and the caller may try again later
// without counting a failed attempt.
var ErrNoCapacity = errors.New("no free worker")
