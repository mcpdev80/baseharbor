# Erste Schritte

Mit BaseHarbor kannst du eine vorhandene Anwendung übernehmen oder eine neue erstellen. Du benötigst die `baha`-CLI und ein eingerichtetes Docker- oder Podman-Target. Falls noch keines vorhanden ist, siehe [Targets einrichten](../cli/targets.md).

Der Installer prüft die gerade installierte Binärdatei und gibt die Zeile aus, die dieses
Verzeichnis in deine `PATH` aufnimmt. Führe diese Zeile in derselben Shell aus und
prüfe dann die Binärdatei, die du gleich verwendest:

```bash
export PATH="$HOME/.local/bin:$PATH"
baha system version
```

`baha system version` muss aus `~/.local/bin/baha` antworten, also aus der von dem
Installer geprüften Binärdatei. Behalte diesen genauen Pfad bei, wenn ein älteres
`baha` früher in deiner `PATH` steht. Jeder `baha`-Befehl in dieser Anleitung ist in
dieser ersten Shell ausführbar.

Der Installer prüft das heruntergeladene Archiv mit `sha256sum` gegen die
Release-Checksumme. Auf macOS ist `sha256sum` nicht standardmäßig auf dem
Shell-`PATH`, daher weicht der Installer auf `shasum -a 256` aus und schlägt nur
fehl, wenn beide Werkzeuge fehlen.

### Auf macOS installieren

Der Installer installiert das Darwin-Artefakt für die aktuelle Architektur. Auf
einem Apple-Silicon-Mac wählt er `darwin/arm64`, auf einem Intel-Mac wählt er
`darwin/amd64`:

```bash
curl -fsSL https://raw.githubusercontent.com/mcpdev80/baseharbor/main/scripts/install.sh | bash
export PATH="$HOME/.local/bin:$PATH"
baha system version
```

macOS kann den heruntergeladenen Installer und die installierte `baha` mit einem
Quarantäne-Attribut markieren. Gatekeeper blockiert danach den ersten Start, bis
du ihn freigibst. Zeige ein heruntergeladenes File im Finder über „Informationen"
auf, oder prüfe sie mit `xattr`; bei einem Befehl wirst du möglicherweise
aufgefordert, den Zugang in den Systemeinstellungen zu bestätigen. Gib
BaseHarbor dort frei, um es zu verwenden. Das behält die Gatekeeper-Schützung
aktiv und fordert nicht, sie zu deaktivieren.

## Ausführung in WSL2

Wenn Sie unter Windows arbeiten, läuft BaseHarbor innerhalb von WSL2, nicht in PowerShell
oder in einer eigenständigen VM. Installieren Sie die Linux-CLI in einem WSL2-Terminal
und verwenden Sie VS Code mit der WSL-Erweiterung, um Ihren Projektordner aus WSL2 heraus
zu öffnen.

### Voraussetzungen

- Windows 10/11 mit aktiviertem WSL2 (`wsl --install` in PowerShell als Administrator)
- Eine registrierte und laufende WSL2-Distribution (z. B. Ubuntu)
- VS Code mit der [WSL-Erweiterung](https://marketplace.visualstudio.com/items?ms-vscode-remote.remote-wsl)

### CLI in WSL2 installieren

Öffnen Sie ein WSL2-Terminal (nicht PowerShell, nicht eine eigenständige VM):

```bash
# Inside your WSL2 distribution
curl -fsSL https://raw.githubusercontent.com/mcpdev80/baseharbor/main/scripts/install.sh | bash
export PATH="$HOME/.local/bin:$PATH"
baha system version
```

### Projekt mit VS Code öffnen

Wechseln Sie in Ihrem WSL2-Terminal in Ihr Projektverzeichnis und öffnen Sie es mit VS Code:

```bash
cd ~/src/my-project
code .
```

VS Code fordert Sie auf, die WSL-Erweiterung zu installieren, falls sie noch nicht installiert
ist. Dies verbindet VS Code mit Ihrer WSL2-Umgebung, sodass Sie Dateien direkt im WSL2-Dateisystem
bearbeiten können.

Richten Sie vor dem lokalen Deployment die Rootless Docker Engine in der WSL2-Distribution
ein. Die [Anleitung für WSL2 Dev Local](../how-to/wsl2-dev-local.md) beschreibt die Schritte.
Für einen vorbereiteten Core folgen Sie der [Workstation-Einrichtung](../how-to/remote-workstation.md).

## Vorhandene Anwendung übernehmen

Öffne das Repository deiner Anwendung und führe aus:

```bash
baha app setup inspect .
baha app setup init
baha app plan
baha app up
baha app status
```

`inspect` erkennt die Workloads, ohne Dateien zu verändern. `init` erstellt die Anwendungsbeschreibung und fragt nur bei notwendigen Entscheidungen nach. `plan` zeigt die geplanten Änderungen, `up` führt sie aus. `status` zeigt den Zustand und die Adresse der Anwendung.

Bei Problemen hilft `baha app doctor`. Mit `baha app down` stoppst du die Anwendung, ohne persistente Daten zu löschen. `baha app up` startet sie erneut.

Bei eindeutig erkannten Repositories kannst du für die Automatisierung `baha app setup init --quick` verwenden. Bei Mehrdeutigkeiten ist eine ausdrückliche Auswahl notwendig.

## Neue Anwendung erstellen

Nenne das Mutterverzeichnis ausdrücklich, damit das Beispiel in ein eigenes
Verzeichnis schreibt und ein anderes Checkout unberührt bleibt:

```bash
mkdir -p "$HOME/src/examples"
baha app setup new orders-api --directory "$HOME/src/examples" --stack go --http --sql
cd "$HOME/src/examples/orders-api"
baha app plan
baha app up -e dev
baha app status
```

`--directory` wählt das Mutterverzeichnis, das `orders-api` erhält; dabei entsteht das
Projekt `$HOME/src/examples/orders-api`. Es schreibt niemals in dein aktuelles
Repository. Ein Pfad mit Leerzeichen funktioniert ebenso, weil der Wert ein einzelnes
Argument bleibt, in Anführungszeichen gesetzt.

Das Beispiel erstellt eine Go-HTTP-Anwendung mit PostgreSQL. Die drei Ergebnisse
unten sind getrennte Tatsachen: das Scaffold hat Projektdateien geschrieben, `up`
hat die Core-Bereitschaft gemeldet und `status` meldet die laufende Anwendung.

```bash
ls "$HOME/src/examples/orders-api"          # scaffold wrote project files
baha app status                             # Core readiness and the application URL
```

Prüfe danach, dass die laufende Anwendung tatsächlich antwortet.
`baha app open --print` gibt den verifizierten HTTPS-Endpunkt aus und erfindet nie
eine Adresse; frage dessen `/healthz` ab:

```bash
url="$(baha app open --print)"
curl -sS "${url%/}/healthz"
```

Eine echte HTTP-Antwort ist der letzte Schritt und wird weder durch erzeugte Dateien
noch durch die Core-Bereitschaft allein belegt. Bei Docker und rootless Podman können
die Ports unterschiedlich sein.

## Was passiert beim ersten Start?

Eine lokale Anwendung ohne verwaltete Dienste benötigt keinen Core. Fordert sie beispielsweise SQL oder Secrets an, verwendet BaseHarbor eine passende Installation oder fragt vor deren Einrichtung um Zustimmung. Im nichtinteraktiven Modus wird Core nicht stillschweigend installiert.

Gegebenenfalls fragt BaseHarbor nach erforderlichen Secrets, dem Ablageort einer Wiederherstellungsdatei oder einem Port. Geheimnisse werden ohne sichtbare Eingabe erfasst. Die Erstellung der Projektdateien startet noch keine Anwendung.

Wenn deine Deployment-Richtlinie eine Operator-Sitzung verlangt, schließe sie vor dem
Anwendungslebenszyklus ab und prüfe die Sitzung erneut:

```bash
baha access login -e dev
baha access whoami -e dev
```

Ein nicht konfiguriertes trusted-local `dev` benötigt keinen Operator-Login. Die
Einrichtung des ersten Operators steht unter
[Operator-Bootstrap](../cli/security-trust.md).

Für einen getrennten Entwicklungsrechner und Core-Host siehe [Entwicklungsrechner verbinden](../how-to/remote-workstation.md). Die Einrichtung des ersten Operators und das Enrollment entfernter Hosts sind eigenständige Abläufe.

## Mehr erfahren

[Anwendungsanforderungen](../how-to/application-needs.md) · [Targets](../cli/targets.md) · [Umgebungen](../how-to/environments.md) · [Lokaler, Remote- und Team-Workflow](../how-to/local-remote-team-workflow.md) · [PostgreSQL](../how-to/postgres.md) · [Backup und Restore](../how-to/backup-restore.md) · [CLI-Referenz](../cli/command-index.md)
