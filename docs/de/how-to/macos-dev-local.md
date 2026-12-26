# Dev Local auf Apple Silicon

Verwende das native arm64-CLI von BaseHarbor mit Docker Desktop oder einer Rootless Podman Machine auf demselben Mac. Die Engine führt Linux-Workloads in ihrer eigenen VM aus.

## Arbeitsverzeichnis vorbereiten

Installiere das native CLI aus den [Release-Downloads](https://github.com/mcpdev80/baseharbor/releases/tag/v0.4.29). Prüfe das Darwin-arm64-Archiv anhand der veröffentlichten Prüfsummen. Installiere [Go](https://go.dev/doc/install) für die lokale Sperrprüfung und [ORAS](https://oras.land/docs/installation/) für die Prüfung des Runtime-Images. Beide Werkzeuge müssen in `PATH` liegen.

Lege ein eigenes Verzeichnis für das Projekt, den BaseHarbor-Zustand und Wiederherstellungsdateien an. Verwende für diese Installation immer dasselbe Zustandsverzeichnis.

```bash
dev_root="$HOME/baseharbor-dev"
mkdir -p "$dev_root"
chmod 700 "$dev_root"
export BASEHARBOR_STATE_DIR="$dev_root/state"
baha system version
```

Lege das Anwendungsrepository unter diesem Verzeichnis ab. Verwende beim Wechsel der Engine ein separates Zustandsverzeichnis.

## Docker Desktop

Installiere und starte die signierte Docker-Desktop-App samt Docker-CLI und Compose-Plug-in. Setze unter **Settings → Resources** ein Speicherplatzlimit und übernimm die Änderung. Gib unter **File sharing** das Arbeitsverzeichnis frei. Entferne Freigaben, die das Verzeichnis des Docker-Desktop-Sockets einschließen. Dazu zählt auch eine Freigabe des gesamten Home-Verzeichnisses. Andere benötigte Freigaben kannst du behalten, sofern sie das Socket-Verzeichnis ausschließen. [Docker-Desktop-Einstellungen](https://docs.docker.com/desktop/settings-and-maintenance/settings/)

Wähle im selben macOS-Terminal den Benutzersocket von Docker Desktop und prüfe, ob Docker Desktop antwortet.

```bash
unset DOCKER_CONTEXT
export DOCKER_HOST="unix://$HOME/.docker/run/docker.sock"
docker info --format '{{.OperatingSystem}}'
docker compose version
baha platform local doctor --json
```

Vor dem ersten Start sollte Doctor den Docker-Endpunkt als verifiziert ausweisen. Der Daemon meldet Rootful-Betrieb innerhalb seiner Linux-VM. BaseHarbor verifiziert diese lokale VM und den Benutzersocket, bevor es den Erststart zulässt.

## Podman Machine

Verwende eine Rootless Machine mit AppleHV. Binde das Arbeitsverzeichnis im Gast unter demselben Pfad ein. Das Beispiel verwendet eine VM mit 8 GiB RAM. Passe CPU, Arbeitsspeicher und Speicherplatz an deine Anwendungen an. [Einrichtung von Podman Machine](https://docs.podman.io/en/latest/markdown/podman-machine-init.1.html)

```bash
unset CONTAINER_HOST CONTAINER_CONNECTION
podman machine init --provider applehv --rootful=false --memory 8192 \
  --disk-size 50 --volume "$dev_root:$dev_root" baha-dev
podman machine start baha-dev
podman system connection default baha-dev
podman info --format '{{.Host.Security.Rootless}}'
baha target new podman-local --runtime-provider podman \
  --access local-podman --reference local --default
baha platform local doctor --json
```

Verwende die Rootless-Verbindung der Machine. Die Prüfung gibt dafür `true` aus. Bei einer vorhandenen Machine prüfst du zuerst, ob das Arbeitsverzeichnis eingebunden ist, und wählst ihre Rootless-Verbindung aus. Registriere dann das BaseHarbor-Target.

## Core starten und Projekt ausführen

```bash
baha platform local up --yes
baha platform local doctor --json
baha system trust export --output ./baseharbor-dev-ca.pem
```

Warte, bis Core bereit ist. Prüfe, ob die Entwicklungs-Hostnamen auf Loopback auflösen. Prüfe die exportierte CA und füge sie vor der Browser-Anmeldung manuell zum Vertrauen deines Benutzerschlüsselbunds hinzu. Für einzelne Terminalanfragen kannst du `curl --cacert ./baseharbor-dev-ca.pem` verwenden. [Lokales Entwicklungsvertrauen](../cli/security-trust.md)

```bash
baha access tenant init -e dev
baha access whoami
```

Richte den ersten Operator mit **Managed/shared Keycloak** ein und schließe die Anmeldung im Browser ab. Die Einrichtung des Tenants beschreibt der [Core-Workflow](../cli/core.md).

Für ein neues Repository folge der [Anleitung zur ersten Application](../tutorials/getting-started.md). Prüfe ein vorhandenes Repository mit `baha app setup inspect .`. Führe dann `baha app setup init`, `baha app plan` und `baha app up` aus. `baha app doctor` prüft die Betriebsbereitschaft. `baha app open --print` zeigt die Entwicklungs-URL mit HTTPS an.

Mit `baha app setup destroy NAME` entfernst du eine einzelne Application. Mit `baha platform destroy` entfernst du die eigene Installation nach Prüfung der betroffenen Targets und Daten. Beende eine Podman Machine erst nach der BaseHarbor-Bereinigung.
