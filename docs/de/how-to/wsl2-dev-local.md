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
# Überprüfen, ob WSL2 erkannt wird
cat /proc/version | grep -i wsl

# Systemd überprüfen (falls aktiviert)
ls /run/systemd/system

# Docker-Verfügbarkeit überprüfen
docker info
```

## Anwendung ausführen

### 1. Ein Dev-Local-Verzeichnis erstellen

Erstellen Sie ein Verzeichnis für Ihre Anwendung:

```bash
mkdir -p ~/dev/my-app
cd ~/dev/my-app
```

### 2. Eine Anwendung konfigurieren

Erstellen Sie eine `baseharbor.yaml`:

```yaml
apiVersion: baseharbor/v1
kind: Application
metadata:
  name: my-app
spec:
  services:
    - name: web
      image: nginx:alpine
      ports:
        - "8080:80"
```

### 3. Anwendung bereitstellen

```bash
baha app apply -f baseharbor.yaml
```

BaseHarbor erkennt automatisch, dass es in WSL2 läuft, und nutzt die lokale Container-Runtime.

### 4. Anwendung überprüfen

```bash
baha app status
curl http://localhost:8080
```

### 5. Anwendung entfernen

```bash
baha app destroy my-app
```

Dies entfernt nur die Ressourcen dieser Anwendung, ohne andere Container oder Daten zu beeinflussen.

## WSL2-Erkennung

BaseHarbor erkennt WSL2 automatisch durch:

- `/proc/version` enthält "microsoft" oder "WSL2"
- Vorhandensein von `/usr/lib/wsl`
- Vorhandensein von `WSL_INTEROP` oder `WSL_DISTRO_NAME`

Die Erkennung erfolgt beim Start jeder BaseHarbor-Operation und wählt automatisch die passende Runtime-Konfiguration.

## Kapazitätsüberwachung

In WSL2 können die verfügbaren Ressourcen begrenzt sein. BaseHarbor überwacht:

- Verfügbaren Speicher (RAM)
- Verfügbaren Speicherplatz
- CPU-Kapazität

Wenn die Kapazität nicht ausreicht, warnt BaseHarbor und verweigert die Bereitstellung unter Umständen.

## Fehlerbehebung

### "Docker ist nicht erreichbar"

Überprüfen Sie, ob der Docker-Dienst läuft:

```bash
sudo systemctl status docker
```

Starten Sie ihn bei Bedarf:

```bash
sudo systemctl start docker
```

### "Permission denied" beim Docker-Zugriff

Fügen Sie Ihren Benutzer zur Docker-Gruppe hinzu:

```bash
sudo usermod -aG docker $USER
newgrp docker
```

### WSL2-Speichergrenzen anpassen

WSL2 gibt standardmäßig nur 50% des Systemspeichers frei. Sie können dies in der `.wslconfig` anpassen, die Sie unter `%USERPROFILE%\.wslconfig` erstellen:

```ini
[wsl2]
memory=8GB
processors=4
```

Danach führen Sie in PowerShell aus:

```powershell
wsl --shutdown
```

### Datei-Zugriff von Windows-Laufwerken

Wenn Sie auf Dateien auf Windows-Laufwerken zugreifen müssen, sind diese in WSL2 unter `/mnt/` verfügbar:

- Windows-Laufwerk `C:` ist unter `/mnt/c/` gemountet
- Windows-Laufwerk `D:` ist unter `/mnt/d/` gemountet

Beispiel:

```bash
# Von WSL2 aus
cd /mnt/c/Users/YourName/projects/myapp
baha app up
```

**Hinweis:** Für bessere Leistung sollten Projektdateien im WSL2-Dateisystem (z. B. `~/projects/`) und nicht auf Windows-Laufwerken gespeichert werden.

## Einschränkungen

- **Kein Windows-Interop**: BaseHarbor führt nur Linux-Anwendungen in WSL2 aus, nicht Windows-Anwendungen direkt
- **Netzwerk-Limits**: WSL2 hat andere Netzwerk-Eigenschaften als natives Linux;某些 Netzwerkfunktionen können eingeschränkt sein
- **Performance**: Datei-I/O auf Windows-Laufwerken (`/mnt/c/`) ist langsamer als im nativen WSL2-Dateisystem
- **Speicher-Limits**: WSL2 gibt standardmäßig nur 50% des Systemspeichers frei; dies kann in `%USERPROFILE%\.wslconfig` angepasst werden

## Weitere Informationen

- [WSL2-Installationsanleitung](https://docs.microsoft.com/windows/wsl/install)
- [BaseHarbor-Architektur](../explanation/architecture.md)
- [Plattform-Unterstützung](../reference/platform-support.md)