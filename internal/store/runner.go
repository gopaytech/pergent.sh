package store

// The runners that can launch a Job. A run, review member or security scan
// records the one that started it. Rows from before the column are
// RunnerKubernetes.
const (
	RunnerKubernetes = "kubernetes"
	RunnerSubstrate  = "substrate"
)
