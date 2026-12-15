package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/applicationsecret"
	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/openbao"
)

var appSecretInput io.Reader = os.Stdin
var appSecretReadHidden = readApplicationSecretFromTerminal
var appSecretIsTerminal = appInitReaderIsTerminal

func appSecretCommand(store application.Store) *cli.Command {
	command := &cli.Command{
		Name:    "secret",
		Summary: "Manage application secret values without printing them",
		Usage:   "baha app data secrets <command> [options]",
		Long:    "Stores application secret values in the application's isolated managed secret namespace. Inside a repository containing baseharbor.yaml the application NAME may be omitted.",
	}
	command.Children = []*cli.Command{
		{
			Name:    "set",
			Summary: "Create or replace one secret value from stdin or a file",
			Usage:   "baha app data secrets set [NAME] KEY [--stdin | --file PATH] [--category CATEGORY]",
			Long:    "In an interactive terminal, omitting an input option securely prompts with terminal echo disabled. --stdin and --file remain deterministic automation paths. Secret values are never accepted as command-line arguments or printed. An optional --category stores a non-secret label with this value.",
			Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
				filtered, format, err := parseReadOutputArgs(args, "secret")
				if err != nil {
					return err
				}
				category, secretArgs, err := splitSecretSetCategory(filtered)
				if err != nil {
					return err
				}
				args = secretArgs
				name, key, err := parseSecretSetArgs(args)
				if err != nil {
					return err
				}
				if target, targetErr := effectiveTarget(ctx); targetErr == nil && target.AccessProvider != "" && target.AccessProvider != "local" {
					selection, selectErr := application.ResolveRepositoryEnvironment(".", applicationEnvironmentOverride)
					if selectErr != nil {
						return selectErr
					}
					if name != "" && name != selection.Manifest.Name {
						return usageError("remote secret application does not match the current repository", "Run the command from the registered application's repository or omit NAME.")
					}
					value, readErr := readSecretSetValueInteractive(ctx, args, appSecretInput, out, key)
					if readErr != nil {
						return readErr
					}
					defer zeroBytes(value)
					result, setErr := remoteSetApplicationSecret(ctx, target, selection.Manifest.Name, selection.Environment, key, value, category)
					if setErr != nil {
						return setErr
					}
					if format == outputJSON {
						return writeJSON(out, result)
					}
					term := cli.NewTerminal(ctx, out, errOut)
					term.Header(selection.Manifest.Name, selection.Environment)
					term.Section("Secrets")
					term.Result("UPDATED", "secret", key)
					return nil
				}
				resolved, err := resolveSecretApplication(ctx, store, name, "secret set")
				if err != nil {
					return err
				}
				result, err := setApplicationSecretWithCategory(ctx, resolved, key, category, func() ([]byte, error) { return readSecretSetValueInteractive(ctx, args, appSecretInput, out, key) })
				if err != nil {
					return err
				}
				if format == outputJSON {
					return writeJSON(out, result)
				}
				term := cli.NewTerminal(ctx, out, errOut)
				term.Header(resolved.Manifest.Name, resolved.Manifest.Environment)
				term.Section("Secrets")
				term.Result("UPDATED", "secret", key)
				return nil
			},
		},
		{
			Name:    "list",
			Summary: "List managed secrets with values masked by default",
			Usage:   "baha app data secrets list [NAME] [--key KEY] [--reveal]",
			Long:    "List managed application secret names. Use --key KEY to select one. The human terminal can show authorized values with --reveal. JSON output contains only metadata.",
			Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
				filtered, format, err := parseReadOutputArgs(args, "secret")
				if err != nil {
					return err
				}
				name, key, reveal, err := parseSecretListArgs(filtered)
				if err != nil {
					return err
				}
				if reveal && (format == outputJSON || noInput(ctx) || !appSecretIsTerminal(appSecretInput) || !cli.IsTerminal(out)) {
					return usageError("secret reveal requires interactive terminal output",
						"Use --reveal in a terminal without --json or --no-input.")
				}
				resolved, err := resolveSecretApplication(ctx, store, name, "secret list")
				if err != nil {
					return err
				}
				if reveal {
					if err := authorizeHumanReveal(ctx, resolved.Target.Name, resolved.Manifest.Environment, resolved.Manifest.ApplicationID); err != nil {
						return err
					}
				}
				configured, err := listApplicationSecrets(ctx, resolved)
				if err != nil {
					if reveal {
						recordRevealFailed(ctx, resolved.Target.Name, resolved.Manifest.Environment,
							resolved.Manifest.ApplicationID, errors.New("could not list managed secrets"))
					}
					return err
				}
				if key != "" {
					configured = selectApplicationSecret(configured, key)
					if len(configured) == 0 {
						notFound := machine.NewError(machine.ErrorNotFound, "Managed secret not found.",
							"Run 'baha app data secrets list' to see the available names.", false)
						if reveal {
							recordRevealFailed(ctx, resolved.Target.Name, resolved.Manifest.Environment,
								resolved.Manifest.ApplicationID, notFound)
						}
						return notFound
					}
				}
				if format == outputJSON {
					return writeJSON(out, map[string]any{"application": resolved.Manifest.Name, "secrets": configured})
				}
				if len(configured) == 0 {
					fmt.Fprintln(out, "No application secrets configured.")
					return nil
				}
				if reveal {
					return revealListedApplicationSecrets(ctx, resolved, configured, out)
				}
				fmt.Fprintln(out, "KEY\tVALUE\tCATEGORY")
				for _, item := range configured {
					fmt.Fprintf(out, "%s\t<masked>\t%q\n", item.Name, item.Category)
				}
				return nil
			},
		},
		{
			Name:    "delete",
			Summary: "Permanently delete one secret and all of its KV versions",
			Usage:   "baha app data secrets delete [NAME] KEY [--yes]",
			Long:    "Without --yes, validates the application secret scope and prints a read-only deletion preview. Inside a repository omit NAME.",
			Run: func(ctx context.Context, args []string, out, errOut io.Writer) error {
				filtered, format, err := parseReadOutputArgs(args, "secret")
				if err != nil {
					return err
				}
				args = filtered
				name, key, yes, err := parseSecretDeleteArgs(args)
				if err != nil {
					return err
				}
				resolved, err := resolveSecretApplication(ctx, store, name, "secret delete")
				if err != nil {
					return err
				}
				result, err := deleteApplicationSecret(ctx, resolved, key, yes)
				if err != nil {
					return err
				}
				if format == outputJSON {
					return writeJSON(out, result)
				}
				appName := resolved.Manifest.Name
				if !yes {
					fmt.Fprintf(out, "Would permanently delete secret %s from application %s (%s), including all managed versions.\n", key, appName, resolved.Manifest.Environment)
					fmt.Fprintln(out, "No changes were made. Re-run with --yes to confirm.")
					return nil
				}
				term := cli.NewTerminal(ctx, out, errOut)
				term.Header(resolved.Manifest.Name, resolved.Manifest.Environment)
				term.Section("Secrets")
				term.Result("DELETED", "secret", key+" permanently deleted")
				return nil
			},
		},
	}
	command.Children = append(command.Children, appSecretTLSSetCommand(store))
	return command
}

func splitSecretSetCategory(args []string) (string, []string, error) {
	const hint = "Use --category with a non-secret label."
	var category string
	filtered := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--file" && i+1 < len(args) {
			filtered = append(filtered, arg, args[i+1])
			i++
			continue
		}
		if arg != "--category" && !strings.HasPrefix(arg, "--category=") {
			filtered = append(filtered, arg)
			continue
		}
		if category != "" {
			return "", nil, usageError("--category can only be specified once", hint)
		}
		value := strings.TrimPrefix(arg, "--category=")
		if arg == "--category" {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "--") {
				return "", nil, usageError("--category requires a label", hint)
			}
			i++
			value = args[i]
		}
		if strings.TrimSpace(value) == "" {
			return "", nil, usageError("--category requires a label", hint)
		}
		category = value
	}
	return category, filtered, nil
}

func parseSecretListArgs(args []string) (name, key string, reveal bool, err error) {
	const hint = "Use 'baha app data secrets list [NAME] [--key KEY] [--reveal]'."
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--reveal":
			reveal = true
		case arg == "--key" || strings.HasPrefix(arg, "--key="):
			if key != "" {
				return "", "", false, usageError("--key may only be specified once", hint)
			}
			value := strings.TrimPrefix(arg, "--key=")
			if arg == "--key" {
				if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
					return "", "", false, usageError("--key requires a secret name", hint)
				}
				i++
				value = args[i]
			}
			key = strings.TrimSpace(value)
			if key == "" {
				return "", "", false, usageError("--key requires a secret name", hint)
			}
		case strings.HasPrefix(arg, "-"):
			return "", "", false, unknownOptionUsage("baha app data secrets list", arg, "--key", "--reveal")
		default:
			if name != "" {
				return "", "", false, usageError("baha app data secrets list accepts at most one application NAME", hint)
			}
			name = arg
		}
	}
	return name, key, reveal, nil
}

func selectApplicationSecret(items []applicationsecret.Metadata, key string) []applicationsecret.Metadata {
	for _, item := range items {
		if item.Name == key {
			return []applicationsecret.Metadata{item}
		}
	}
	return nil
}

func revealListedApplicationSecrets(ctx context.Context, resolved resolvedApplication, items []applicationsecret.Metadata, out io.Writer) error {
	target, environment, appID := resolved.Target.Name, resolved.Manifest.Environment, resolved.Manifest.ApplicationID
	service, err := resolvedApplicationSecretService(ctx, resolved)
	if err != nil {
		recordRevealFailed(ctx, target, environment, appID, errors.New("managed secret service unavailable"))
		return err
	}
	keys := make([]string, 0, len(items))
	for _, item := range items {
		keys = append(keys, item.Name)
	}
	values, err := service.GetMany(ctx, resolved.Manifest.Name, keys)
	defer func() {
		for _, value := range values {
			zeroBytes(value)
		}
	}()
	if err == nil {
		for _, key := range keys {
			if _, found := values[key]; !found {
				err = openbao.ErrApplicationSecretNotFound
				break
			}
		}
	}
	if err != nil {
		recordRevealFailed(ctx, target, environment, appID, errors.New("could not read selected managed secrets"))
		return err
	}
	for _, key := range keys {
		if _, err := fmt.Fprintf(out, "%s=%q\n", key, values[key]); err != nil {
			failure := errors.New("could not write secret reveal to the terminal")
			recordRevealFailed(ctx, target, environment, appID, failure)
			return failure
		}
	}
	recordRevealSuccess(ctx, target, environment, appID)
	return nil
}

func resolveSecretApplication(ctx context.Context, store application.Store, name, command string) (resolvedApplication, error) {
	if name == "" {
		return resolveApplication(ctx, store, nil, command)
	}
	return resolveApplication(ctx, store, []string{name}, command)
}

func parseSecretSetArgs(args []string) (string, string, error) {
	var positional []string
	stdin := false
	filePath := ""
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--stdin":
			stdin = true
		case arg == "--file":
			if i+1 >= len(args) {
				return "", "", usageError("--file requires a path", "Usage: baha app data secrets set [NAME] KEY (--stdin | --file PATH)")
			}
			i++
			filePath = args[i]
		case strings.HasPrefix(arg, "--file="):
			filePath = strings.TrimPrefix(arg, "--file=")
		case strings.HasPrefix(arg, "-"):
			return "", "", usageError("unknown option "+arg, "Usage: baha app data secrets set [NAME] KEY (--stdin | --file PATH)")
		default:
			positional = append(positional, arg)
		}
	}
	if len(positional) < 1 || len(positional) > 2 {
		return "", "", usageError("baha app data secrets set requires KEY and accepts optional NAME", "Inside a repository: baha app data secrets set API_TOKEN --stdin")
	}
	if stdin && filePath != "" {
		return "", "", usageError("baha app data secrets set accepts only one explicit input source", "Use either --stdin or --file PATH.")
	}
	if filePath != "" && strings.TrimSpace(filePath) == "" {
		return "", "", usageError("--file path is empty", "Provide a readable file path.")
	}
	if len(positional) == 1 {
		return "", positional[0], nil
	}
	return positional[0], positional[1], nil
}

func secretSetFilePath(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "--file" && i+1 < len(args) {
			return args[i+1]
		}
		if strings.HasPrefix(args[i], "--file=") {
			return strings.TrimPrefix(args[i], "--file=")
		}
	}
	return ""
}

func readSecretSetValueInteractive(ctx context.Context, args []string, stdin io.Reader, out io.Writer, key string) ([]byte, error) {
	if path := secretSetFilePath(args); path != "" {
		return readSecretSetValue(args, stdin)
	}
	if hasOption(args, "--stdin") {
		return readSecretSetValue(args, stdin)
	}
	if noInput(ctx) {
		return nil, usageError("secret value input is required in --no-input mode", "Use 'baha app data secrets set "+key+" --stdin' or --file PATH.")
	}
	if !appSecretIsTerminal(stdin) {
		return nil, usageError("interactive secret entry requires a terminal", "Use 'baha app data secrets set "+key+" --stdin' for scripts/CI.")
	}
	return appSecretReadHidden(stdin, out, key)
}

func readApplicationSecretFromTerminal(input io.Reader, out io.Writer, key string) ([]byte, error) {
	return readApplicationSecretFromTerminalBuffered(input, nil, out, key)
}

func readApplicationSecretFromTerminalBuffered(input io.Reader, reader *bufio.Reader, out io.Writer, key string) ([]byte, error) {
	file, ok := input.(*os.File)
	if !ok {
		return nil, errors.New("secure application secret entry requires a terminal")
	}
	if reader == nil {
		reader = bufio.NewReader(file)
	}
	value, err := readHiddenTerminalLineBuffered(file, reader, out, key+" value: ")
	if err != nil {
		return nil, err
	}
	if len(value) == 0 {
		return nil, errors.New("application secret value is empty")
	}
	if len(value) > 1<<20 {
		zeroBytes(value)
		zeroBytes(value)
		return nil, errors.New("application secret value exceeds the 1048576-byte limit")
	}
	confirmation, err := readHiddenTerminalLineBuffered(file, reader, out, key+" value again: ")
	if err != nil {
		zeroBytes(value)
		return nil, err
	}
	defer zeroBytes(confirmation)
	if !bytes.Equal(value, confirmation) {
		zeroBytes(value)
		return nil, errors.New("application secret confirmation does not match; no changes were made")
	}
	return value, nil
}

func readSecretSetValue(args []string, stdin io.Reader) ([]byte, error) {
	if path := secretSetFilePath(args); path != "" {
		file, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("open application secret file: %w", err)
		}
		defer file.Close()
		return readSecretValue(file)
	}
	return readSecretValue(stdin)
}

func parseSecretDeleteArgs(args []string) (string, string, bool, error) {
	var positional []string
	yes := false
	for _, arg := range args {
		switch {
		case arg == "--yes":
			yes = true
		case strings.HasPrefix(arg, "-"):
			return "", "", false, usageError("unknown option "+arg, "Usage: baha app data secrets delete [NAME] KEY [--yes]")
		default:
			positional = append(positional, arg)
		}
	}
	if len(positional) < 1 || len(positional) > 2 {
		return "", "", false, usageError("baha app data secrets delete requires KEY and accepts optional NAME", "Inside a repository: baha app data secrets delete API_TOKEN --yes")
	}
	if len(positional) == 1 {
		return "", positional[0], yes, nil
	}
	return positional[0], positional[1], yes, nil
}

func readSecretValue(reader io.Reader) ([]byte, error) {
	value, err := io.ReadAll(io.LimitReader(reader, (1<<20)+1))
	if err != nil {
		zeroBytes(value)
		return nil, errors.New("read application secret failed")
	}
	if len(value) > 1<<20 {
		return nil, errors.New("application secret value exceeds the 1048576-byte limit")
	}
	if len(value) == 0 {
		return nil, errors.New("application secret value is empty")
	}
	return value, nil
}
