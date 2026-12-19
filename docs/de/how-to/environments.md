# Deployment-Umgebung wählen

Die Umgebung steuert Policy, Placement und geschützten Deployment-Zustand. Sie macht aus SQL-Intent keine Produktwahl.

## Die ausgewählte Umgebung prüfen

`baha env show` zeigt den Namen der Umgebung, ihre stabile ID und das
ausgewählte Target an. Gib einen Namen an oder setze `BASEHARBOR_ENVIRONMENT`.
Skripte erhalten mit `-o json` das JSON-Dokument im Format v1.

```bash
baha env show dev
baha env show dev -o json
```

## Entwicklung vor dem Start prüfen

Im Application-Repository mit konfiguriertem Runtime-Target:

```bash
baha app plan -e dev
baha app up -e dev
baha app status -e dev
baha app doctor -e dev
```

Application, Umgebung und Target der Ausgabe prüfen, bevor URLs oder Daten verwendet werden.

Test-Policy ohne Deployment vergleichen:

```bash
baha app plan -e test
baha app policy check -e test
baha app policy explain -e test
```

| Umgebung | Zweck |
| --- | --- |
| `dev` | Sichere lokale Entwicklung |
| `test` | Produktionsnahe Validierung |
| `prod` | Restriktiver, auditierbarer Betrieb |

Ein grünes Dev-Deployment beweist weder Freigabe noch Konfiguration von Test/Prod. Ein anderes Target wird ausdrücklich gewählt, etwa `baha --target docker-dev plan -e test`. Umgebung ersetzt keine Target-/Provider-Einrichtung.

## Umgebung prüfen und löschen

`baha env destroy NAME` fährt die Deployments der ausgewählten Umgebung herunter, bevor die Identität der Umgebung entfernt wird. Er hat zwei Datenbereiche:

- `--keep-data` (der Standard) stoppt jedes ausgewählte Deployment, erhält aber dessen persistente Daten, Recovery-Material und Deployment-Eigentümer;
- `--delete-data` zerstört die ausgewählten Deployments dauerhaft und erfordert eine gesonderte, ausdrückliche Zustimmung zur Datenlöschung.

Der Befehl trennt den Datenbereich von der endgültigen Bestätigung. `--confirm-delete-data` liefert die gesonderte Zustimmung, die `--delete-data` braucht; `--yes` bestätigt das Deployment-Aus, ersetzt aber nicht die Zustimmung zur Datenlöschung. `baha env destroy NAME --delete-data --yes` scheitert daher weiterhin ohne `--confirm-delete-data`. Deployments in anderen Umgebungen, ihre gemeinsamen Dienste und Node-Hosts bleiben erhalten.

```bash
baha env destroy NAME --keep-data
baha env destroy NAME --delete-data --confirm-delete-data --yes
```

`baha app setup destroy NAME` ist eine andere Operation: Es entfernt eine einzelne Application und ihre ausschließlich eigenen Daten, unabhängig von der Umgebung. `baha platform destroy` wirkt installationsweit und entfernt die gesamte BaseHarbor-Installation über alle konfigurierten Targets, nicht eine einzelne Umgebung.

[Kanonische Anleitung (EN)](https://mcpdev80.github.io/baseharbor/how-to/environments/).


Technische Kennungen: `orders-api`, `BASEHARBOR_ENVIRONMENT`.
