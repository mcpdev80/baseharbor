# WSL2 Dev Local Reise

Diese Anleitung zeigt, wie Sie BaseHarbor-Anwendungen in einer echten WSL2-Umgebung unter Windows ausführen.

## Voraussetzungen

- Windows 10/11 mit WSL2-Unterstützung
- Eine registrierte WSL2-Distribution (Ubuntu, Debian usw.)
- Docker oder Podman innerhalb von WSL2 installiert
- Systemd in WSL2 aktiviert (optional, aber empfohlen)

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

### 2. Systemd aktivieren (empfohlen)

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
wsl --shutdown
```

### 3. Eine Container-Runtime installieren

**Option A: Docker innerhalb von WSL2**

```bash
curl -fsSL https://get.docker.com -o get-docker.sh
sudo sh get-docker.sh
sudo usermod -aG docker $USER
```

Melden Sie sich ab und wieder an, damit die Gruppenänderungen wirksam werden.

**Option B: Docker Desktop-Integration**

Wenn Sie Docker Desktop für Windows mit WSL2-Backend installiert haben, ist Docker innerhalb von WSL2 automatisch verfügbar. Überprüfen Sie:

```bash
docker --version
```

**Option C: Podman innerhalb von WSL2**

```bash
sudo apt-get update
sudo apt-get install -y podman
```

### 4. BaseHarbor CLI installieren

In Ihrem WSL2-Terminal:

```bash
curl -fsSL https://raw.githubusercontent.com/mcpdev80/baseharbor/main/scripts/install.sh | bash
export PATH="$HOME/.local/bin:$PATH"
baha system version
```

## WSL2-Umgebung überprüfen

BaseHarbor erkennt WSL2-Umgebungen automatisch. Um die Erkennung zu überprüfen:

```bash
# Check that WSL2 is detected
cat /proc/version | grep -i wsl

# Check systemd (if enabled)
ls /run/systemd/system

# Check Docker availability
docker info

# Or check Podman
podman info
```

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

### Auf die Anwendung zugreifen

```bash
url="$(baha app open --print)"
curl -sS "${url%/}/healthz"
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

### Docker nicht verfügbar

Wenn Docker nicht erkannt wird:

```bash
# Check Docker socket
ls -la /var/run/docker.sock

# Check DOCKER_HOST environment variable
echo $DOCKER_HOST

# For Docker Desktop integration, verify Windows Docker Desktop is running
```

### Zugriff verweigert

Wenn Sie Berechtigungsfehler mit Docker erhalten:

```bash
# Add user to docker group
sudo usermod -aG docker $USER

# Log out and back in, or restart WSL2
```

## Einschränkungen

- **Performance:** Datei-I/O auf Windows-Mounts (`/mnt/c/`) ist langsamer als im nativen WSL2-Dateisystem
- **Netzwerk:** WSL2 verwendet NAT-Netzwerk; Port-Weiterleitung kann für externen Zugriff erforderlich sein
- **Systemd:** Einige Funktionen erfordern Systemd, das in neueren WSL2-Versionen explizit aktiviert werden muss
- **Speicher:** WSL2 hat standardmäßige Speicher-Limits; passen Sie `.wslconfig` für speicherintensive Anwendungen an

## Verifikationsstatus

Die folgenden Aspekte sind dokumentiert, aber in echten WSL2-Umgebungen **nicht verifiziert**:

- **Reale Windows/WSL2 Compose-Messwerte:** Performance-Metriken und Ressourcenverbrauch in tatsächlichen WSL2-Umgebungen wurden nicht systematisch gemessen. Benutzer sollten ihr spezifisches Setup benchmarken.
- **WSL2-CI-Laufzeit:** Im Repository ist kein WSL2/Windows-Actions-Runner registriert (der einzige Self-Hosted-Runner ist der Linux-Runner `baha-k3s-runner-01`), und es wurde kein kompatibles Hosted-Image für echtes WSL2 mit echter Engine nachgewiesen. Gemäß den Release-Regeln von v0.4.29 bleibt dieser Runtime-Lane ausdrücklich **unverifiziert**; ein übersprungener Job oder eine native Windows-Compilation wird niemals als WSL2-Nachweis gewertet. Fokussierte Tests binden den Dev-Local-Check an den realen Host (`internal/hostplatform/wsl2_devlocal_test.go`): Außerhalb von echtem WSL2 muss er fail-closed mit typisierten Diagnosen scheitern und nie als WSL2 bestehen; der echte WSL2-Zweig läuft nur unter GOOS=linux mit echter Engine. Der exklusive Dev-Local-Cleanup mit Erhalt von Fremdressourcen ist durch fokussierte Ownership-Tests abgedeckt (`cmd/baha/app_devlocal_cleanup_ownership_test.go`); die breite Suite bleibt auf Linux.
- **Kapazitätslimits:** Die oben gezeigten `.wslconfig`-Speicher-/Prozessorlimits sind Beispiele. Die tatsächlich verfügbare Kapazität hängt von Ihrer Windows-Host-Konfiguration und WSL2-Einstellungen ab.

Für verifizierten Produktionseinsatz testen Sie Ihre spezifische WSL2-Distribution und Runtime-Kombination vor dem Deployment.

## Nächste Schritte

- [Application needs](application-needs.md)
- [Targets](../cli/targets.md)
- [Environments](environments.md)