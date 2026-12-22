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
wsl --install -d <Distributionsname>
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

Installieren Sie Docker oder Podman innerhalb von WSL2:

```bash
# Docker (empfohlen für Dev Local)
curl -fsSL https://get.docker.com -o get-docker.sh
sudo sh get-docker.sh
sudo usermod -aG docker $USER

# Oder Podman (rootless)
sudo apt update
sudo apt install -y podman
```

Melden Sie sich nach der Docker-Installation ab und wieder an, oder führen Sie aus:

```bash
newgrp docker
```

### 4. BaseHarbor CLI installieren

Installieren Sie die Linux-Binary in WSL2:

```bash
# Binary von der Release-Seite herunterladen
wget https://github.com/mcpdev80/baseharbor/releases/download/v0.4.22/baha-linux-amd64
chmod +x baha-linux-amd64
sudo mv baha-linux-amd64 /usr/local/bin/baha
```

Oder aus dem Quellcode bauen:

```bash
git clone https://github.com/mcpdev80/baseharbor.git
cd baseharbor
go build -o /usr/local/bin/baha ./cmd/baha
```

## Anwendung ausführen

### 1. Ein Dev-Local-Verzeichnis erstellen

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

### "Systemd ist nicht aktiviert"

BaseHarbor funktioniert auch ohne Systemd, aber某些 Funktionen (wie automatische Neustarts) stehen dann nicht zur Verfügung. Aktivieren Sie Systemd wie oben beschrieben.

### WSL2-Erkennung funktioniert nicht

Stellen Sie sicher, dass Sie in einer echten WSL2-Umgebung laufen:

```bash
# In WSL2 ausführen
cat /proc/version | grep -i microsoft
```

Wenn dies keinen Output liefert, laufen Sie möglicherweise in einer normalen Linux-Umgebung oder in einem Container.

## Einschränkungen

- **Kein Windows-Interop**: BaseHarbor führt nur Linux-Anwendungen in WSL2 aus, nicht Windows-Anwendungen direkt
- **Netzwerk-Limits**: WSL2 hat andere Netzwerk-Eigenschaften als natives Linux;某些 Netzwerkfunktionen können eingeschränkt sein
- **Performance**: Datei-I/O über Windows-Dateisysteme kann langsamer sein als auf nativem Linux
- **Speicher-Limits**: WSL2 gibt standardmäßig nur 50% des Systemspeichers frei; dies kann in `.wslconfig` angepasst werden

## Weitere Informationen

- [WSL2-Installationsanleitung](https://docs.microsoft.com/windows/wsl/install)
- [BaseHarbor-Architektur](../explanation/architecture.md)
- [Plattform-Unterstützung](../reference/platform-support.md)