package main

import (
	"context"
	"io"

	"github.com/mcpdev80/baseharbor/internal/cli"
)

func appSourceCommand() *cli.Command {
	return &cli.Command{
		Name:    "source",
		Summary: "Manage local multi-repository workspace mappings",
		Usage:   "baha app source [<init|map|list|resolve|status|update|path|add|remove|component> [options]]",
		Long:    "With no subcommand, opens the guided multi-repository workspace setup. Portable source identity is kept in .baseharbor/sources.yaml while developer-local checkout paths stay in XDG configuration and never become Application Intent. Sources are Git repositories, local directories or OCI images; components are optional unique identities and several components may share one source.",
		Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
			if len(args) != 0 {
				return usageError("baha app source does not accept positional arguments", "Run 'baha app source' for guided setup or choose init, map, list, resolve, status or update.")
			}
			if noInput(ctx) || !readerIsTerminal(appWorkspaceInput) {
				return usageError("interactive app source requires a terminal", "Use 'baha app source init' and 'baha app source map' for deterministic non-interactive setup.")
			}
			return runAppWorkspaceWizard(ctx, out)
		},
		Children: []*cli.Command{
			appWorkspaceInitCommand(),
			appWorkspaceMapCommand(),
			appWorkspaceShowCommand(),
			appWorkspaceResolveCommand(),
			appWorkspaceStatusCommand(),
			appWorkspaceUpdateCommand(),
			appWorkspacePathCommand(),
			appWorkspaceSourceAddCommand(),
			appWorkspaceSourceRemoveCommand(),
			appWorkspaceComponentCommand(),
		},
	}
}
