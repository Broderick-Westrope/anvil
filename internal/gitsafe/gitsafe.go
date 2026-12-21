// Package gitsafe holds the git settings Anvil uses when it runs git itself
// on repos agents write.
package gitsafe

// Config switches off the repo config that would run commands in Anvil's
// process (an agent could set core.fsmonitor or an external diff) and keeps
// signature text out of log output. Pass it before the git subcommand.
var Config = []string{"-c", "core.fsmonitor=false", "-c", "diff.external=", "-c", "log.showSignature=false"}

// ReadEnv is the environment entry for git reads: without optional locks, a
// read never takes an index.lock that makes a lead's git in the same repo
// fail.
const ReadEnv = "GIT_OPTIONAL_LOCKS=0"
