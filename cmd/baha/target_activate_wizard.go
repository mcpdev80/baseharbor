package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/deployment"
)

func selectContextTarget(ctx context.Context, out io.Writer) (string, error) {
	if noInput(ctx) || !readerIsTerminal(appNewInput) {
		return "", usageError("context use needs a name in non-interactive mode", "Run baha target list and then baha context use NAME.")
	}
	cfg, err := deployment.LoadConfig()
	if err != nil {
		return "", err
	}
	names := cfg.TargetNames()
	if _, ok := cfg.Targets["local"]; !ok {
		names = append(names, "local")
	}
	sort.Strings(names)
	if len(names) == 0 {
		return "", usageError("no target available", "Run baha target new to create one.")
	}
	fmt.Fprintln(out, "Select a deployment Target:")
	for i, name := range names {
		fmt.Fprintf(out, "  %d  %s\n", i+1, name)
	}
	reader := bufio.NewReader(appNewInput)
	var selected string
	for {
		fmt.Fprint(out, "Choice (number, name, or cancel): ")
		line, readErr := reader.ReadString('\n')
		if readErr != nil && strings.TrimSpace(line) == "" {
			return "", fmt.Errorf("read target selection: %w", readErr)
		}
		choice := strings.TrimSpace(line)
		if strings.EqualFold(choice, "cancel") || strings.EqualFold(choice, "q") {
			fmt.Fprintln(out, "Cancelled. No changes were made.")
			return "", nil
		}
		selected, _ = resolveTargetWizardChoice(names, choice)
		if selected != "" {
			break
		}
		fmt.Fprintln(out, "Invalid selection. Choose a displayed name or number, or cancel.")
	}
	return selected, nil
}

func resolveTargetWizardChoice(names []string, choice string) (string, bool) {
	if index, err := strconv.Atoi(choice); err == nil {
		if index >= 1 && index <= len(names) {
			return names[index-1], true
		}
		return "", false
	}
	for _, name := range names {
		if name == choice {
			return name, true
		}
	}
	return "", false
}
