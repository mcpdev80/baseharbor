# Shell und Bedienung

`baha system shell completion bash|zsh|fish` erzeugt lesend Completion. `baha system shell init bash|zsh|fish` liefert Helfer für Target-Aktivierung und Prompt. `baha system shell render-prompt` zeigt Shell-lokalen Kontext; `baha system tui` öffnet die interaktive Oberfläche, sofern verfügbar.

Prompt-Rendering startet oder verändert keine Runtime. Shell-Helfer sind optional; explizites `--target` funktioniert ohne sie.

## Bash

Generierte Helfer zunächst ansehen, dann bei Bedarf in dieser Shell laden:

```text
baha system shell completion bash
baha system shell completion zsh
baha system shell completion fish
```

Nach Prüfung der Datei, mit bereits vorhandenem Target `docker-dev`:

```text
baha system shell init bash
baha system shell init zsh
baha system shell init fish
```

Completion für diese Bash-Sitzung:

```bash
baha system shell init bash > /tmp/baseharbor-shell.bash
source /tmp/baseharbor-shell.bash
baha context use docker-dev
baha system shell render-prompt
baha context clear
```

Zsh/Fish verwenden ihre jeweiligen Skripte. Dauerhaftes Laden ist eine eigene Entscheidung für deine Shell-Konfiguration.

[Exakte Befehle (EN)](https://mcpdev80.github.io/baseharbor/cli/shell-ux/).


## Zusätzliche Befehlsbeispiele

```bash
source <(baha system shell completion bash)
```


Technische Bezeichner: `baha app `.

`baha system tui` liest bei einem entfernten Core-Target alle Ansichten über dessen verifizierte Verbindung, wie `status` und `doctor`. Lokale Deployment-Dateien werden dafür nicht verwendet. Im App-Repository erscheint die App, außerhalb die Core-Übersicht. Auch `baha system tui --json` beachtet das ausgewählte Target.
