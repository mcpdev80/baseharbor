# Host-Plattform, Endpunkteigentum und Kapazität

Diese Spezifikation definiert D1 und D2 für die
[Host-Plattform-Grenze](capability-first-v0425.md). Maßgeblich sind die
[Entscheidungen für v0.4.29](https://github.com/mcpdev80/baseharbor-plan/blob/main/releases/v0.4.29.md#reviewed-decisions)
und die [englische Spezifikation](https://mcpdev80.github.io/baseharbor/spec/host-platform-ownership-capacity/).

## D1 — Eigentum an Endpunkt und VM

Vor einer Operation MUSS der Runtime-Adapter nachweisen, dass der Endpunkt zur
ausgewählten laufenden Engine oder VM, ihrem Eigentümer und ihrer Zugriffsgrenze
gehört. `PlatformIdentity` liefert die vom Adapter ermittelte stabile Identität.
`ValidatePlatformIdentity` vergleicht diese mit der erwarteten Bindung.
Kontextname, Programmname, Socket-Pfad, Host-Betriebssystem und gemeldeter
Rootful-Modus sind für sich genommen lediglich Hinweise bei der Suche.

Bei unbekanntem Eigentum oder einer Abweichung MUSS die Operation mit einem
typisierten `Unsupported`-Ergebnis enden. Es enthält Ursache, Hinweise zur
Behebung und den nächsten Schritt. Ein Rückfall auf einen privilegierten
Host-Daemon ist in beiden Fällen unzulässig.

Beobachtete Privilegien und Ausführungsort bleiben getrennte Fakten.
`vm-isolated` erfordert einen eigenen Nachweis und ist Rootless hinsichtlich
der Sicherheit nicht gleichgestellt. Eigentum an VM-Ressourcen und Rechte für
Host-Bind-Mounts und Dateifreigaben müssen geprüft werden. Workload-Regeln,
Benutzerauswahl und die ausdrückliche Zustimmung zu einem privilegierten
Host-Daemon bleiben maßgeblich.

## D2 — Effektive Laufzeitkapazität

`HostResourceObservations` liefert für jede Metrik eine `ResourceObservation`
mit Wert, Quelle, Zeitstempel und Qualität (`measured` für gemessen,
`estimated` für geschätzt und `unknown` für unbekannt). Die leere Struktur
steht für einen fehlenden Nachweis. Ein gemessener Nullwert mit gültiger Quelle
und gültigem Zeitstempel ist ein tatsächlicher Nullwert.

Aufrufer MÜSSEN jede benötigte Metrik einzeln prüfen. `ValidateFresh` lehnt
negative Werte, unbekannte oder ungültige Qualität, fehlende Quellen und
Zeitstempel außerhalb des Aktualitätsfensters ab. Der Aufrufer gibt den
Prüfzeitpunkt und ein positives Höchstalter an. Ein Zeitstempel exakt an der
Altersgrenze ist aktuell. Ein fehlender oder zukünftiger Zeitstempel gilt als
veraltet. Eine validierte Schätzung bleibt eine Schätzung. Bei unvollständigen
Beobachtungen sind nur die tatsächlich nachgewiesenen Metriken verwertbar.

Der Runtime-Beobachter ermittelt die Identität und die anwendbaren Limits der
ausgewählten Engine oder VM. Für die Zulassung gilt das begrenzende Budget.
Veraltete oder fehlende Pflichtnachweise schließen SAFE aus. Physischer
Host-RAM reicht als Nachweis effektiver Laufzeitkapazität nicht aus.
`MemTotal` ist die Gesamtkapazität. `MemFree` allein bestimmt `MemAvailable`
nicht. VM-Gesamtspeicher abzüglich Container-Statistiken ist eine Teilschätzung.
Sie reicht allein nicht für SAFE. Verfügbaren Speicher, Speicherdruck und
Limits möglichst ohne Zustandsänderung so erfassen, wie die Runtime sie sieht.
Unsicherheit über das typisierte Zulassungs- und Behebungsmodell melden.

## Konformitätstests für Adapter

Adaptertests können `internal/hostplatform/hostplatformtest` importieren.
`CheckEndpointOwnership` prüft die Adapteroperation mit Testdaten für die
Herkunft des Endpunkts. Die Test-Callbacks erfassen Aufrufe des ausgewählten
Endpunkts und des privilegierten Fallbacks unmittelbar an deren Eintrittspunkten.
`CheckResourceObservations` vergleicht die Adapterausgabe für kontrollierte
Testdaten, darunter veraltete, geschätzte und teilweise fehlende Metriken.
`CheckUnsupported` prüft die Diagnose aus einer Adapteroperation.

## Zuständigkeiten der Aufrufstellen

Die Liste umfasst das ursprüngliche Inventar und den macOS-Nachtrag aus
[#819](https://github.com/mcpdev80/baseharbor/issues/819).

| Aufrufstelle | Zuständigkeit | Aufgabe |
| --- | --- | --- |
| `internal/hostresource/memory.go` | Host-Plattform | Linux-Speicher- und Druckmessung über `/proc/meminfo` und PSI. |
| `cmd/baha/app_memory_preflight.go` | Lokaler Client | Zeigt Kapazitätsfehler und Linux-spezifische Behebungshinweise. |
| `cmd/baha/app_backup_restore_guided.go`, `cmd/baha/guided_password_file_{linux,darwin}.go` | Host-Plattform | Temporäre Übergabe geheimer Daten und Terminalzugriff. Der geführte Ablauf nutzt die plattformspezifischen Implementierungen aus #882. |
| `internal/hosttrust/hosttrust.go` | Host-Plattform | Installation von System-Vertrauensankern und Erkennung der verfügbaren Funktionen. |
| `internal/operatorauth/login.go`, `cmd/baha/human_open.go` | Host-Plattform | Gemeinsamer Browserstart für Anmeldung und CLI-Übergabe. |
| `internal/health/doctor.go`, `cmd/baha/control_plane_operations.go` | Lokaler Client | Meldet Betriebssystem, gefundene Programme und nachgewiesene Unterstützung. Das Auffinden allein reicht als Nachweis nicht aus. |
| `cmd/baha/update.go`, `.goreleaser.yaml`, `scripts/install.sh`, `.github/workflows/release.yml` | Lokaler Client und Distribution | Artefakt- und Plattformauswahl, Installation, Aktualisierung und Attestierung. |
| `internal/runtime/`, `internal/deployment/`, `internal/orgconfig/`, `internal/operatorauth/config.go` | Host-Plattform und portable Standardbibliothek | XDG-Defaults, Zustandsverzeichnisse und eigene Home-Fallbacks sind Pfadregeln. `os.UserCacheDir`, Pfadverknüpfungen und gewöhnliche Dateizugriffe nutzen direkt die portable Standardbibliothek. |
| `cmd/baha/tui_host_resources.go` | Lokaler Client | Die Darstellung nutzt Kapazitätsnachweise. Direkte `/proc`-Zugriffe gehören zur Erfassung auf dem Host. |
| `internal/runtime/terminal/process_other.go`, `internal/runtimeexplorer/terminal.go` | Host-Plattform | PTY-Verfügbarkeit und Terminalzugriff. Der Runtime Explorer nutzt die Terminalfunktion. |
| `internal/runtime/docker_engine.go` | Runtime Provider | Ausgewählte Engine sowie beobachtete Privilegien und Isolation (D1). |
| `internal/providers/runtime/podman/provider.go`, `quadlet_runtime.go` (same package) | Runtime Provider | Quadlet-Verfügbarkeit und Workload-Realisierung über `systemctl --user`. |
| `internal/application/workload_security.go` | Runtime Provider | Der Engine-Beobachter liefert Fakten zum ausgewählten Socket. Die Workload-Sicherheitslogik bleibt für Mount-Regeln zuständig. |
| `cmd/baha/node.go` | Target Access | Node-Installation und zugehöriger Benutzerdienst. Target Access meldet fehlende Unterstützung. |
| `internal/devgateway/gateway.go`, `internal/devgateway/render.go` | Host-Plattform und Runtime Provider | Loopback-Verhalten und Adressfamilien sind Host-Fakten. Der Runtime Provider veröffentlicht Ports. Erreichbarkeit über die vorgesehenen IPv4- und IPv6-Pfade prüfen. |
