package kube

import "errors"

// ErrAlreadyExists is what a Launch returns when a Job of that name is
// already there: a leftover of an earlier attempt. Callers test for it with
// errors.Is, so they need not know which backend started the Job.
var ErrAlreadyExists = errors.New("already exists")
