# Shell and UX commands

## Completion

```text
baha system shell completion bash
baha system shell completion zsh
baha system shell completion fish
```

Completion is read-only.

## Shell initialization

```text
baha system shell init bash
baha system shell init zsh
baha system shell init fish
```

Shell initialization emits Target activation/prompt integration helpers.

## Prompt

`baha system shell render-prompt` renders shell-local BaseHarbor context.

## TUI

`baha system tui` exposes the interactive terminal interface where available. With a remote Core Target, all views read the selected Core through its verified connection, just like `status` and `doctor`; local deployment caches are not used. Inside an application repository it shows that application, otherwise the Core overview. `baha system tui --json` follows the same Target selection.

Shell helpers must not silently contact or mutate a runtime merely to render a prompt.

## Example: load helpers in Bash

Inspect the generated helpers, then load them into the current shell if you want Target activation and prompt integration:

```bash
baha system shell init bash > /tmp/baseharbor-shell.bash
source /tmp/baseharbor-shell.bash
baha context use docker-dev
baha system shell render-prompt
baha context clear
```

The `docker-dev` Target must already exist. Prompt rendering uses shell-local context and does not start a runtime. Loading a script changes this shell's functions; it is not required to use explicit `--target` invocations.

## Example: Bash completion for this session

```bash
source <(baha system shell completion bash)
```

Afterward, type `baha app ` and press Tab to discover subcommands. Persist this in your shell startup configuration only if you want it in future sessions. Zsh and Fish use their corresponding generated completion scripts rather than Bash process-substitution syntax.
