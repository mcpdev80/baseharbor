package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/deployment"
)

func runGuidedNewLocalTarget(ctx context.Context, out, errOut io.Writer) error {
	if noInput(ctx) || !readerIsTerminal(appNewInput) {
		return usageError("target creation requires choices in non-interactive mode", "Use 'baha target new NAME --runtime-provider docker --access local --reference local' or run interactively.")
	}
	return guidedNewLocalTargetWithInput(ctx, appNewInput, out, errOut)
}

func guidedNewLocalTargetWithInput(ctx context.Context, in io.Reader, out, errOut io.Writer) error {
	reader := bufio.NewReader(in)
	steps := []struct{ label, defaultValue string }{
		{"Target name", ""},
		{"Runtime (docker/podman)", "docker"},
		{"Scope", "default"},
		{"Make the default target? (yes/no)", "no"},
	}
	answers := make([]string, len(steps))
	for step := 0; step < len(steps); {
		current := steps[step]
		fallback := current.defaultValue
		if answers[step] != "" {
			fallback = answers[step]
		}
		if fallback == "" {
			fmt.Fprintf(out, "%s (back/cancel): ", current.label)
		} else {
			fmt.Fprintf(out, "%s [%s] (back/cancel): ", current.label, fallback)
		}
		value, err := reader.ReadString('\n')
		if errors.Is(err, io.EOF) {
			fmt.Fprintln(out, "Cancelled. No changes were made.")
			return nil
		}
		if err != nil {
			return fmt.Errorf("read target configuration: %w", err)
		}
		value = strings.TrimSpace(value)
		switch strings.ToLower(value) {
		case "cancel", "q":
			fmt.Fprintln(out, "Cancelled. No changes were made.")
			return nil
		case "back":
			if step > 0 {
				step--
			}
			continue
		}
		if value == "" {
			value = fallback
		}
		switch step {
		case 0:
			if err := deployment.ValidateTargetName(value); err != nil {
				fmt.Fprintf(out, "Invalid target name: %v. Try again.\n", err)
				continue
			}
		case 1:
			if value != "docker" && value != "podman" {
				fmt.Fprintln(out, "Choose docker or podman. Remote/advanced targets use 'baha target new'.")
				continue
			}
		case 2:
			if value == "" {
				fmt.Fprintln(out, "Scope cannot be empty.")
				continue
			}
		case 3:
			if value != "yes" && value != "no" {
				fmt.Fprintln(out, "Choose yes or no.")
				continue
			}
		}
		answers[step] = value
		step++
	}
	args := []string{answers[0], "--runtime-provider", answers[1], "--access", "local", "--reference", "local", "--scope", answers[2]}
	if answers[3] == "yes" {
		args = append(args, "--default")
	}
	fmt.Fprintf(out, "Create target %s with %s runtime, local access and scope %s? [y/N]: ", answers[0], answers[1], answers[2])
	confirm, err := reader.ReadString('\n')
	if errors.Is(err, io.EOF) {
		fmt.Fprintln(out, "Cancelled. No changes were made.")
		return nil
	}
	if err != nil {
		return fmt.Errorf("read target creation confirmation: %w", err)
	}
	if strings.TrimSpace(strings.ToLower(confirm)) != "y" && strings.TrimSpace(strings.ToLower(confirm)) != "yes" {
		fmt.Fprintln(out, "Cancelled. No changes were made.")
		return nil
	}
	policyArgs, err := guidedTargetDeploymentPolicy(reader, out)
	if err != nil {
		return err
	}
	return createTarget(ctx, append(args, policyArgs...), out, errOut)
}

func guidedCreateProvider(ctx context.Context, out, errOut io.Writer) error {
	if noInput(ctx) || !readerIsTerminal(appNewInput) {
		return usageError("provider ID is required for non-interactive creation", "Run 'baha platform provider author init namespace/name --path DIR'.")
	}
	return guidedCreateProviderWithInput(ctx, appNewInput, out, errOut)
}

func guidedCreateProviderWithInput(ctx context.Context, in io.Reader, out, errOut io.Writer) error {
	reader := bufio.NewReader(in)
	fmt.Fprintln(out, "Create a Capability Provider extension.")
	fmt.Fprint(out, "Provider ID (namespace/name, or cancel): ")
	id, err := reader.ReadString('\n')
	if errors.Is(err, io.EOF) {
		fmt.Fprintln(out, "Cancelled. No files created.")
		return nil
	}
	if err != nil {
		return fmt.Errorf("read provider ID: %w", err)
	}
	id = strings.TrimSpace(id)
	if strings.EqualFold(id, "cancel") || strings.EqualFold(id, "q") {
		fmt.Fprintln(out, "Cancelled. No files created.")
		return nil
	}
	if !strings.Contains(id, "/") {
		return usageError("provider ID must use namespace/name", "Example: baha platform provider author init company/postgres --path ./postgres")
	}
	fmt.Fprintf(out, "Create the provider skeleton for %s in the default directory? [y/N]: ", id)
	confirmation, err := reader.ReadString('\n')
	if errors.Is(err, io.EOF) {
		fmt.Fprintln(out, "Cancelled. No files created.")
		return nil
	}
	if err != nil {
		return fmt.Errorf("read provider creation confirmation: %w", err)
	}
	if !isAffirmative(strings.TrimSpace(confirmation)) {
		fmt.Fprintln(out, "Cancelled. No files created.")
		return nil
	}
	return providerInitCommand().Run(ctx, []string{id}, out, errOut)
}
func isAffirmative(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "y", "yes", "j", "ja":
		return true
	default:
		return false
	}
}
