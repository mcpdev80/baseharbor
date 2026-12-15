package main

import "strings"

type appUpOptions struct {
	Name                string
	Yes                 bool
	SkipMemoryPreflight bool
}

func parseAppUpOptions(args []string) (appUpOptions, error) {
	var opts appUpOptions
	for _, arg := range args {
		switch arg {
		case "--yes":
			opts.Yes = true
		case "--skip-memory-preflight":
			opts.SkipMemoryPreflight = true
		default:
			if strings.HasPrefix(arg, "-") {
				return opts, unknownOptionUsage("baha app up", arg, "--yes", "--skip-memory-preflight")
			}
			if opts.Name != "" {
				return opts, usageError("baha app up accepts at most one NAME", "Run 'baha app up --help' for usage.")
			}
			opts.Name = arg
		}
	}
	return opts, nil
}
