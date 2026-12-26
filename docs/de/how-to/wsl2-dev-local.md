# WSL2 Dev Local Reise

Diese Anleitung zeigt, wie Sie BaseHarbor-Anwendungen in einer echten WSL2-Umgebung unter Windows ausführen.

## Voraussetzungen

- Windows 10/11 mit WSL2-Unterstützung
- Eine registrierte WSL2-Distribution (Ubuntu, Debian usw.)
- Rootless Docker Engine mit Compose V2 innerhalb der WSL2-Distribution
- Systemd in der WSL2-Distribution aktiviert

## Installation in WSL2

### 1. WSL2 und eine Distribution installieren

Öffnen Sie PowerShell als Administrator:

```powershell
wsl --install
```

Dies installiert WSL2 und standardmäßig Ubuntu. Um eine bestimmte Distribution zu installieren:

```powershell
wsl --list --online
wsl --install -d <DistributionName>
```

### 2. Systemd aktivieren

Bearbeiten Sie in Ihrer WSL2-Distribution `/etc/wsl.conf`:

```bash
sudo nano /etc/wsl.conf
```

Fügen Sie hinzu:

```ini
[boot]
systemd=true
```

Starten Sie WSL2 dann aus PowerShell neu:

```powershell
wsl --terminate <DistributionName>
```

### 3. Rootless Docker Engine installieren

Wenn Sie Docker Desktop für andere Projekte verwenden, wählen Sie für diese Einrichtung eine WSL2-Distribution ohne Desktop-Integration. Installieren Sie Docker Engine mit Compose V2 in der Linux-Distribution und richten Sie nach der [Docker-Anleitung für Rootless](https://docs.docker.com/engine/security/rootless/) einen Daemon für Ihr Linux-Benutzerkonto ein. Führen Sie die folgenden Befehle im WSL2-Terminal als normaler Benutzer aus.

```bash
systemctl --user start docker.service
unset DOCKER_CONTEXT
export DOCKER_HOST="unix://${XDG_RUNTIME_DIR:?Start a WSL2 user session}/docker.sock"
socket="${DOCKER_HOST#unix://}"
test -S "$socket" && test -O "$socket" && test ! -L "$socket"
docker info --format '{{json .SecurityOptions}}'
docker compose version
```

Die Sicherheitsoptionen von Docker müssen `name=rootless` enthalten. Behalten Sie diese Socket-Auswahl im Terminal auch für die BaseHarbor-Befehle bei. Wenn `systemctl --user` fehlschlägt, prüfen Sie zuerst [Systemd und die Benutzersitzung in WSL2](https://learn.microsoft.com/en-us/windows/wsl/systemd).

Die übliche Docker-Desktop-Integration stellt einen rootful Daemon bereit. Der Erststart von BaseHarbor lehnt diesen Daemon ab, auch wenn `docker info` in WSL2 funktioniert. Für eine Verbindung aus WSL2 zu einem bereits eingerichteten Core verwenden Sie die [Workstation-Einrichtung](remote-workstation.md).

### 4. BaseHarbor CLI installieren

In Ihrem WSL2-Terminal:

```bash
curl -fsSL https://raw.githubusercontent.com/mcpdev80/baseharbor/main/scripts/install.sh | bash
export PATH="$HOME/.local/bin:$PATH"
baha system version
```

## Runtime prüfen und den lokalen Core starten

Prüfen Sie in PowerShell mit `wsl --list --verbose`, ob die Distribution in WSL-Version 2 läuft. Verwenden Sie für die folgenden Befehle dieselbe WSL2-Sitzung und Socket-Auswahl wie oben.

```bash
baha platform local doctor --json
baha --no-input platform local up --yes
baha platform local doctor --json
```

Prüfen Sie vor dem Start, dass Doctor den gewählten Socket als verifiziert und den Docker-Modus als `rootless` ausweist. Bei einem Erststart meldet Doctor erst nach erfolgreichem Bootstrap einen betriebsbereiten Core. Für die Einrichtung des ersten Tenant-Owners folgen Sie der [Core-Einrichtung](../cli/core.md).

### Entwicklungs-Hostnamen auflösen

Prüfen Sie innerhalb der WSL2-Distribution, ob sich die Standardnamen für die Anmeldung und die Beispielanwendung zur Loopback-Adresse auflösen lassen:

```bash
getent ahostsv4 auth.baha.localhost
getent ahostsv4 myapp.baha.localhost
```

Wenn die Distribution einen der Namen nicht auflöst, ergänzen Sie mit `sudoedit /etc/hosts` innerhalb dieser Distribution ausschließlich die fehlenden Namen unter `127.0.0.1`. Wenn beide fehlen, sieht der Eintrag so aus:

```text
127.0.0.1 auth.baha.localhost myapp.baha.localhost
```

Verwenden Sie für die Referenz-Demo `demo.baha.localhost` anstelle von `myapp.baha.localhost`. Prüfen Sie die Auflösung, bevor Sie den ersten Tenant-Owner einrichten. Entfernen Sie beim Rückbau der lokalen Umgebung nur Ihre eigenen Einträge. Folgen Sie für Browser und curl der [Einrichtung der verwalteten lokalen CA](../cli/security-trust.md).

## Eine Dev Local-Anwendung ausführen

### Eine neue Anwendung erstellen

```bash
mkdir -p ~/src/examples
baha app setup new myapp --directory ~/src/examples --stack go --http
cd ~/src/examples/myapp
```

### Planen und bereitstellen

```bash
baha app plan
baha app up -e dev
baha app status
```

### Laufende Container prüfen

Verwenden Sie dasselbe WSL2-Terminal mit dem `DOCKER_HOST` aus Schritt 3. Diese Befehle zeigen die gewählte Rootless Engine, ihre Container und die BaseHarbor-Bindung:

```bash
docker info --format '{{json .SecurityOptions}}'
docker ps
docker compose ls
baha platform local doctor --json
```

Docker meldet `name=rootless`. Doctor zeigt denselben benutzereigenen Socket. Die Oberfläche von Docker Desktop zeigt den Desktop-Daemon. Sie kann leer bleiben, während die separate Rootless Docker Engine in Ihrer WSL2-Distribution BaseHarbor ausführt.

Nach der App-Bereinigung läuft Core weiter. Wenn der Daemon ausschließlich für diese Anleitung verwendet wurde, ist `docker ps -a` leer, nachdem die Anwendung und ihr lokaler Core entfernt wurden.

### Auf die Anwendung zugreifen

```bash
url="$(baha app open --print)"
curl -fsS "${url%/}/healthz"
```

## Nur die Ressourcen der Anwendung entfernen

Um nur die Ressourcen dieser Anwendung zu entfernen und den restlichen Target unberührt zu lassen:

```bash
# Stop the runtime, preserving data for reactivation
baha app down myapp

# Permanently remove the application and its exclusively owned data
baha app setup destroy myapp --yes
```

Vergleichen Sie die Footprint-Anzeige vor und nach der Entfernung: `baha app footprint show myapp` meldet die ausschließlich der Anwendung zugeordneten Ressourcen; nach der Entfernung ist der Footprint der Anwendung verschwunden, während andere Anwendungen und Target-Dienste unberührt bleiben.

Hinweis: `baha system cleanup` ist eine andere, plattformweite Operation, die die im Eigentum dieses Targets stehenden Workstation-Hosts und CA-Vertrauensanker entfernt. Sie ist keine Anwendungs-Bereinigung und darf dafür nicht verwendet werden.

## Windows-Laufwerk-Mountpoints

Dateien auf Windows-Laufwerken sind in WSL2 unter `/mnt/` verfügbar:

- `C:`-Laufwerk → `/mnt/c/`
- `D:`-Laufwerk → `/mnt/d/`

BaseHarbor erkennt diese Mountpoints automatisch. Sie können Ihre Projektdateien unter Windows ablegen und von WSL2 darauf zugreifen:

```bash
# From WSL2
cd /mnt/c/Users/YourName/projects/myapp
baha app up
```

**Hinweis:** Für bessere Leistung sollten Projektdateien im WSL2-Dateisystem (z. B. `~/projects/`) und nicht auf Windows-Mounts gespeichert werden.

## Kapazität und Ressourcen-Inspektion

BaseHarbor hat keinen dedizierten Kapazitätsbefehl. Die Kapazitätsprüfung verbraucht die gewählte Engine und deren tatsächliche Einschränkungen; die Speicher-Preflight läuft als Teil von `baha app up`. Validieren Sie die Anwendung vor einer Mutation und sehen Sie deren Footprint an:

```bash
baha app preflight myapp
baha app footprint show myapp
```

`baha app footprint show` liest den maßgeblichen Target-gebundenen Footprint, ohne Ressourcen zu verändern.

WSL2 hat konfigurierbare Ressourcen-Limits. Um anzupassen:

Erstellen Sie `%USERPROFILE%\.wslconfig` unter Windows:

```ini
[wsl2]
memory=4GB
processors=2
```

Starten Sie WSL2 dann neu:

```powershell
wsl --shutdown
```

## Fehlerbehebung

### WSL2 wird nicht erkannt

Wenn BaseHarbor WSL2 nicht erkennt:

```bash
# Verify WSL2 kernel
cat /proc/version

# Should contain "microsoft-standard-WSL2" or "wsl2"
```

### Systemd läuft nicht

Wenn Systemd nicht läuft:

```bash
# Check if systemd is enabled
ls /run/systemd/system

# If missing, enable in /etc/wsl.conf and restart WSL2
```

### Docker-Socket prüfen

Vergleichen Sie den Endpunkt und Modus aus `baha platform local doctor --json` mit dem Rootless-Socket aus Schritt 3. Falls Docker Desktop oder `/var/run/docker.sock` ausgewählt wurde, prüfen Sie, ob `DOCKER_CONTEXT` gesetzt ist oder der Target einen expliziten Docker-Endpunkt festlegt. Die [Docker-Target-Dokumentation](../cli/targets.md) beschreibt die Reihenfolge der Auswahl.

## Einschränkungen

- **Performance:** Datei-I/O auf Windows-Mounts (`/mnt/c/`) ist langsamer als im nativen WSL2-Dateisystem
- **Netzwerk:** WSL2 verwendet NAT-Netzwerk; Port-Weiterleitung kann für externen Zugriff erforderlich sein
- **Systemd:** Einige Funktionen erfordern Systemd, das in neueren WSL2-Versionen explizit aktiviert werden muss
- **Speicher:** WSL2 hat standardmäßige Speicher-Limits; passen Sie `.wslconfig` für speicherintensive Anwendungen an

## Verifikationsstatus

**Umfang der WSL2-Prüfung in CI:** Der Release-Workflow importiert einen echten WSL2-Gast, startet darin einen isolierten Docker-Daemon, führt einen Container aus und prüft, dass Doctor denselben Daemon erkennt. Dieser Test prüft Engine und Host-Erkennung. Der Rootless-Erststart und das Deployment einer Demo sind eigenständige Nachweise. Den aktuellen Stand finden Sie unter [Plattform-Support](../reference/platform-support.md).

Die folgenden Aspekte sind dokumentiert, aber in echten WSL2-Umgebungen **nicht verifiziert**:

- **Reale Windows/WSL2 Compose-Messwerte:** Performance-Metriken und Ressourcenverbrauch in tatsächlichen WSL2-Umgebungen wurden nicht systematisch gemessen. Benutzer sollten ihr spezifisches Setup benchmarken.
- **Kapazitätslimits:** Die oben gezeigten `.wslconfig`-Speicher-/Prozessorlimits sind Beispiele. Die tatsächlich verfügbare Kapazität hängt von Ihrer Windows-Host-Konfiguration und WSL2-Einstellungen ab.

Für verifizierten Produktionseinsatz testen Sie Ihre spezifische WSL2-Distribution und Runtime-Kombination vor dem Deployment.

## Nächste Schritte

- [Application needs](application-needs.md)
- [Targets](../cli/targets.md)
- [Environments](environments.md)