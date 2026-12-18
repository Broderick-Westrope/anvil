package cmd

// chiefSpawn is what a client passes to the chief host it starts.
type chiefSpawn struct {
	fresh bool
	// moveTo is --cwd, resolved, which moves the chief session there.
	moveTo string
	// herdrPane is the client's pane, recorded as the chief's holder,
	// since a host starts without HERDR_* variables.
	herdrPane string
}

func (s chiefSpawn) serveArgs() []string {
	args := []string{"serve", "--chief"}
	if s.fresh {
		args = append(args, "--fresh")
	}
	if s.moveTo != "" {
		args = append(args, "--cwd", s.moveTo)
	}
	if s.herdrPane != "" {
		args = append(args, "--herdr-pane", s.herdrPane)
	}
	return args
}
