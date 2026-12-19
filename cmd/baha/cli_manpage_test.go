package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const manPageIntro = `.\" Generated from the public CLI help. Regenerate with:
.\" BASEHARBOR_UPDATE_MANPAGE=1 go test ./cmd/baha -run '^TestCLIManPageMatchesHelp$'
.TH BAHA 1 "" "BaseHarbor" "User Commands"
.nh
.ad l
.SH NAME
baha \- manage BaseHarbor installations and isolated application runtimes
.SH SYNOPSIS
.B baha
.I command
.RI [ options ]
.SH DESCRIPTION
BaseHarbor inspects repository manifests, plans infrastructure changes,
and converges application runtimes on deployment Targets.
Use
.B "baha COMMAND --help"
for the full description and examples for a command.
.SH COMMANDS
The following paths are generated from the same command tree as
.BR "baha --help" .
Each entry includes its command-specific usage.
`

const manPageEnd = `.SH CONFIGURATION
A repository's
.B baseharbor.yaml
describes the application.
Use
.B "baha target list"
to inspect configured deployment Targets.
An explicit
.B \-\-target
takes precedence over
.B BASEHARBOR_TARGET
and the configured default Target.
.SH EXAMPLES
.TP
.B "baha app setup init --quick"
Initialize or adopt the current application repository.
.TP
.B "baha app plan"
Review the proposed changes before applying them.
.TP
.B "baha system mcp --help"
Inspect the supported local MCP server commands.
.SH EXIT STATUS
A successful command exits with status zero. Failed validation,
authorization, or execution returns a nonzero status and a diagnostic.
In a noninteractive shell,
.B \-\-no\-input
fails with an actionable diagnostic when input is required.
.SH SECURITY
Use
.B "baha access login"
when a command requires an authenticated operator.
Preview destructive operations and use only the confirmation required for
the intended scope. Application, environment and installation removal have
different scopes. Permanent data deletion requires separate explicit consent
where the command offers it.
Use the default masked view for application environment values when
sharing diagnostics.
.SH SEE ALSO
.BR "baha help" ,
.BR "baha system agent describe"
`

func TestCLIManPageMatchesHelp(t *testing.T) {
	t.Setenv("COLUMNS", "100")
	var manual strings.Builder
	manual.WriteString(manPageIntro)
	outsideApplicationRepository(t, func() {
		surface := rootCommand().HelpSurface()
		for _, entry := range surface {
			if entry.Path == "baha" {
				continue
			}
			summary, _, _ := strings.Cut(entry.Text, "\n")
			_, usage, found := strings.Cut(entry.Text, "\nUsage:\n")
			if !found {
				t.Fatalf("missing usage for %s", entry.Path)
			}
			usage, _, _ = strings.Cut(usage, "\n\n")
			formattedUsage := strings.NewReplacer("\n", "\n.br\n", "|", `|\:`, ",", `,\:`).Replace(manText(strings.TrimSpace(usage)))
			fmt.Fprintf(&manual, ".TP\n.B %s\n%s\n.br\n%s\n",
				manText(entry.Path), manText(summary), formattedUsage)
		}
		root := surface[0]
		_, options, found := strings.Cut(root.Text, "\nGlobal options:\n")
		if !found || root.Path != "baha" {
			t.Fatal("missing global options from the root help")
		}
		options, _, _ = strings.Cut(options, "\n\n")
		fmt.Fprintf(&manual, ".SH GLOBAL OPTIONS\n.nf\n%s\n.fi\n", manText(strings.TrimRight(options, "\n")))
	})
	manual.WriteString(manPageEnd)

	path := filepath.Join(goldenWorkingDirectory, "..", "..", "docs", "man", "baha.1")
	if os.Getenv("BASEHARBOR_UPDATE_MANPAGE") == "1" {
		if err := os.WriteFile(path, []byte(manual.String()), 0644); err != nil {
			t.Fatal(err)
		}
		return
	}
	actual, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(actual) != manual.String() {
		t.Fatal("man page differs from CLI help; regenerate with BASEHARBOR_UPDATE_MANPAGE=1 go test ./cmd/baha -run '^TestCLIManPageMatchesHelp$'")
	}
}

func manText(text string) string {
	text = strings.NewReplacer(`\`, `\e`, "-", `\-`).Replace(text)
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, ".") || strings.HasPrefix(line, "'") {
			lines[i] = `\&` + line
		}
	}
	return strings.Join(lines, "\n")
}
