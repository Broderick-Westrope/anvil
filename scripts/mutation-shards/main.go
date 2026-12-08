// Command mutation-shards splits mutation runs of large packages into
// shards by file. See package mutationshards.
package main

import (
	"os"

	"github.com/Broderick-Westrope/anvil/scripts/mutation-shards/mutationshards"
)

func main() {
	os.Exit(mutationshards.Run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
