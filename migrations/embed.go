package migrations

import _ "embed"

//go:embed 001_init.sql
var InitSQL string

//go:embed 002_trials.sql
var TrialSQL string
