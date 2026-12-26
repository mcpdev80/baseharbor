# Plattformunterstützung

Unterstützung gilt je Betriebssystem, Architektur und Laufzeit. Unter der Matrix findest du frühere Entwicklungsnachweise. Die [Release-Abnahme v0.4.29](https://github.com/mcpdev80/baseharbor-plan/blob/main/tasks/t-20261017-release-0-4-29-qualify.md) ordnet jede erforderliche Prüfung dem endgültigen Quellstand und dem zugehörigen Demo-Pin zu.

| Host / Ausführungsumgebung | Runtime | amd64 | arm64 | Nachweis / Einschränkung |
| --- | --- | --- | --- | --- |
| Natives Linux | Docker / Compose | TESTED (Runtime) | Build und Artefakt veröffentlicht, Runtime unbewiesen | [Kandidaten-Runtime-Abnahme](https://github.com/mcpdev80/baseharbor/actions/runs/51461412758/job/159027585586): ubuntu-latest, Docker-Engine, 9m39s, success; plus die breite Linux-Unit-Suite (Protokollzeile 3) |
| Natives Linux mit User-systemd | Rootless Podman / Quadlet | TESTED (Runtime) | Build und Artefakt veröffentlicht, Runtime unbewiesen | [Kandidaten-Runtime-Abnahme](https://github.com/mcpdev80/baseharbor/actions/runs/51461413224/job/159027592997): ubuntu-latest, rootless Podman + Quadlet, 9m42s, success; User-systemd ist erforderlich |
| WSL2-Linux-Gast | Vorbereitetes TLS/mTLS-Target (Dev Remote; kein Container-Engine-Anspruch) | TESTED (ausgeführte Teilmenge) | Nicht nachgewiesen | [Echte WSL2-Dev-Remote-Journey](https://github.com/mcpdev80/baseharbor/actions/runs/51454249359/job/159003377763): windows-2025 mit echtem importiertem WSL2-Gast, GOOS=linux amd64 im Gast, 2m35s, success. |
| WSL2-Linux-Gast | Rootless Docker / Compose (Dev Local) | Qualifizierter Pfad | Nicht nachgewiesen | [WSL2-Einrichtung](../how-to/wsl2-dev-local.md) und [Release-Abnahme](https://github.com/mcpdev80/baseharbor-plan/blob/main/tasks/t-20261017-release-0-4-29-qualify.md) |
| Natives Windows | Beliebig | Kein unterstütztes Release-Binary und keine qualifizierte Runtime | Nicht unterstützt | Kein natives Windows-Core-Artefakt oder nachgewiesener Lifecycle. Der Doctor verhält sich auf nativem Windows fail-closed und verweist auf einen WSL2-Linux-Gast |
| Natives macOS | Darwin-CLI | Intel-Archiv mit Cross-Build und Paketprüfung | arm64-Archiv mit nativer Portabilitäts-, Installer- und Updater-Prüfung | Gehostete Darwin-Prüfungen (Protokollzeilen 5–10) |
| Natives macOS | Docker Desktop und Rootless Podman Machine (Dev Local) | Runtime nicht nachgewiesen | Qualifizierter Pfad auf Apple Silicon | [Dev-Local-Einrichtung](../how-to/macos-dev-local.md) und [native Runtime-Abnahme](https://github.com/mcpdev80/baseharbor-plan/blob/main/tasks/core-884-tests-macos-runtime-real-mac.md) |
| Linux | Kubernetes / K3s | Architektur-/Adoption-Nachweis | Nicht nachgewiesen | Quellcode-/Adoption-Tests stellen keinen unterstützten Runtime-Provider bereit |
| Linux | OpenShift / OKD | Geplant | Nicht nachgewiesen | Namespace-Design allein begründet keine Runtime-Unterstützung |

Die Release-Artefakte für Linux und Darwin sind für amd64 und arm64 in `.goreleaser.yaml` definiert. Die Runtime-Abnahme muss ihre ursprüngliche Runner-/Host-Identität und Eingabeverweise behalten. Neue Architekturen und Hosts werden erst nach eigenen Lifecycle-, Security-, Ownership-, Recovery- und Cleanup-Nachweisen unterstützt. Browser-Versionen benötigen eigene UI- und Authentifizierungsnachweise.

Für Lifecycle-Befehle wird unter Linux amd64 ein eingebetteter Test für prozessübergreifende Sperren verwendet. Auf anderen Plattformen wird der Test bei Bedarf gebaut. Dazu muss Go in der Laufzeitumgebung von `baha` über `PATH` erreichbar sein. Befehle, die den Test benötigen, brechen ab, wenn er sich nicht bauen oder ausführen lässt.

## Entwicklungsnachweise vom 23. Dezember 2026

Der damalige Plattformstand war `0e8e1d7896017f2761071ae6151d2cfa7e88d2d1` (`develop`, 2026-12-23), der alle gemergten Plattform-Lanes enthält. Die Abhängigkeits-Lanes liefen auf ihren exakten PR-Heads, die dieses Repository per Squash-Merge in den Kandidaten überführt; jede Zeile unten bindet ihren Nachweis an die exakte Quell-SHA, das Betriebssystem, die Architektur, die Engine, den Runner, die Job-URL und die Laufzeit. Für dieses Protokoll wurde keine Lane wiederholt.

| # | Lane | Exakte Quelle | Betriebssystem / Architektur | Engine | Runner | Job | Laufzeit | Ergebnis |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 1 | Native-Linux-Runtime-Abnahme (Docker/Compose) | Kandidat `0e8e1d789` (develop-Push) | Linux amd64 | Docker-Engine | ubuntu-latest | [Job 159027585586](https://github.com/mcpdev80/baseharbor/actions/runs/51461412758/job/159027585586) | 9m39s | success |
| 2 | Native-Linux-Runtime-Abnahme (rootless Podman/Quadlet) | Kandidat `0e8e1d789` (develop-Push) | Linux amd64 | rootless Podman + Quadlet | ubuntu-latest | [Job 159027592997](https://github.com/mcpdev80/baseharbor/actions/runs/51461413224/job/159027592997) | 9m42s | success |
| 3 | Breite Linux-Unit-Suite (Go-Unit-Shards cli-0..cli-3, betroffene Go-Pakete) | `031058154` (PR #2219 Head) | Linux amd64 | — | ubuntu-latest | [Run 51454249359](https://github.com/mcpdev80/baseharbor/actions/runs/51454249359) | Shards 3m21s–5m21s; betroffene Pakete 2m7s | success |
| 4 | Echte WSL2-Dev-Remote-Journey | `e673878bc` (PR #2216 Head), `031058154` (PR #2219 Head) | Windows-Host; echter importierter WSL2-Gast; GOOS=linux amd64 im Gast | vorbereitetes TLS/mTLS-Target (kein Container-Engine-Anspruch) | windows-2025 | [Job 158395060513](https://github.com/mcpdev80/baseharbor/actions/runs/51276905953/job/158395060513), [Job 159003377763](https://github.com/mcpdev80/baseharbor/actions/runs/51454249359/job/159003377763) | 2m17s; 2m35s | success |
| 5 | Gehosteter Darwin-Cross-Build/Vet (arm64 + amd64) | `031058154` (PR #2219 Head, Source-format-Job) | Darwin-Ziele, cross-build | — | ubuntu-latest | [Job 159003166091](https://github.com/mcpdev80/baseharbor/actions/runs/51454249359/job/159003166091) | 2m35s | success |
| 6 | Native-Darwin-Plattformkonformität | `e673878bc` (PR #2216 Head), `aaa0b8e57` (PR #2217 Head) | darwin/arm64 | — | macos-15 | [Job 158395060466](https://github.com/mcpdev80/baseharbor/actions/runs/51276905953/job/158395060466), [Job 157879670612](https://github.com/mcpdev80/baseharbor/actions/runs/51124751848/job/157879670612) | 33s; 41s | success |
| 7 | Native-Windows-Plattformkonformität (WSL2-Grenze) | `e673878bc` (PR #2216 Head), `aaa0b8e57` (PR #2217 Head) | windows/amd64 | — | windows-2025 | [Job 158395060538](https://github.com/mcpdev80/baseharbor/actions/runs/51276905953/job/158395060538), [Job 157879670766](https://github.com/mcpdev80/baseharbor/actions/runs/51124751848/job/157879670766) | 1m1s; 58s | success |
| 8 | Darwin-Hostadapter-Konformität (inkl. Docker-Desktop-Adapterverhalten) | `aaa0b8e57` (PR #2217 Head) | darwin/arm64 | keine echte Engine/VM; deterministische Inject-Fixtures | macos-15 | [Job 157879670548](https://github.com/mcpdev80/baseharbor/actions/runs/51124751848/job/157879670548) | 1m2s | success |
| 9 | Darwin-Installer-Verifizierung (Archivauswahl + Checksummen-Ablehnung) | `f06398723` (PR #2197 Head) | darwin/arm64 | lokales Kandidaten-Archiv via Stub (kein veröffentlichtes Artefakt) | macos-15 | [Job 156457644608](https://github.com/mcpdev80/baseharbor/actions/runs/50703488069/job/156457644608) | 8s | success |
| 10 | Darwin-Self-Update-Tests | `4c49bf989` (PR #2196 Head) | darwin/arm64 | — | macos-15 | [Job 156611060457](https://github.com/mcpdev80/baseharbor/actions/runs/50752036928/job/156611060457) | 1m30s | success |

Darwin-arm64/-amd64-Release-Archive werden mit Checksummen und Provenance-Subjects veröffentlicht (gemergt als [`020155e182144757169038c2fa9cba4fb28dd829`](https://github.com/mcpdev80/baseharbor/commit/020155e182144757169038c2fa9cba4fb28dd829)). Der Release-Source-Preflight-Flow verifiziert den Release-Snapshot und behauptet beide Darwin-Archive samt Checksummen bei der Release-Quellen-Qualifizierung. Die veröffentlichten Darwin-Artefakte werden nach der Freigabe von v0.4.29 verifiziert.

## macOS Dev Local

Die gehostete macOS-CI prüft den Docker-Desktop-Adapter mit kontrollierten
Testdaten sowie die native Darwin-Portabilität und die Archive. Die
Dev-Local-Abnahme verwendet das native Apple-Silicon-CLI und beide echten
lokalen Engines. Die [Mac-Abnahmekarte](https://github.com/mcpdev80/baseharbor-plan/blob/main/tasks/core-884-tests-macos-runtime-real-mac.md) dokumentiert die
Engine-Nachweise. Die [Release-Abnahme](https://github.com/mcpdev80/baseharbor-plan/blob/main/tasks/t-20261017-release-0-4-29-qualify.md) ordnet sie dem eingefrorenen
Kandidaten zu.

## Doctor-Unterstützungsaussagen

Der Doctor meldet das Betriebssystem des Entwicklungsrechners und prüft die
gewählte Laufzeit separat. Folge der Anleitung für die verifizierte lokale
Engine. Unter nativem Windows verweist der Doctor auf einen WSL2-Linux-Gast.

Console und Node Connector sind archivierte Begleitrepositories. BaseHarbor und die Referenz-Demo bilden den aktiven Release-Umfang.
