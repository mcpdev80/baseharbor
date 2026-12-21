# Host-Plattform: Endpunkt-/VM-Eigentum und Laufzeitkapazität

**Status:** Entwurf  
**Version:** 0.1.0  
**Zuletzt aktualisiert:** 2024-12-20

## Übersicht

Dieses Dokument spezifiziert zwei kritische Invarianten für Host-Plattform-Adapter:

1. **D1: Endpunkt-/VM-Eigentum** - Plattformidentitätsvalidierung verhindert Endpunktverwechslung
2. **D2: Effektive Laufzeitkapazität** - Ressourbenbeobachtungen müssen aktuell und validiert sein

Diese Spezifikationen definieren den Vertrag, den Adapter implementieren müssen, um Sicherheitsprobleme und falsche Ressourcenallokationsentscheidungen zu verhindern.

---

## D1: Endpunkt-/VM-Eigentum

### Problemstellung

In Multi-Tenant- oder Multi-Instanz-Umgebungen müssen Adapter überprüfen, dass sie mit dem erwarteten Plattformendpunkt kommunizieren. Ohne Eigentumsvalidierung könnte ein Adapter:

- Daten an die falsche VM oder Container-Instanz senden
- Vertrauliche Informationen über Mandantengrenzen hinweg leaken
- Operationen auf unbeabsichtigten Zielen ausführen

### Spezifikation

Jeder Plattform-Adapter **MUSS** `PlatformIdentity` implementieren und Eigentum validieren, bevor Operationen ausgeführt werden:

```go
type PlatformIdentity interface {
    // PlatformID returns a unique, stable identifier for this platform instance.
    PlatformID() string
    
    // PlatformType returns the platform kind (e.g., "docker", "podman", "kubernetes").
    PlatformType() string
}
```

#### Eigentumsvalidierungsregeln

1. **Eindeutige Identifikation**: Jede Plattform-Instanz muss eine eindeutige `PlatformID()` haben, die über Neustarts stabil bleibt.

2. **Endpunktbindung**: Adapter müssen an eine bestimmte `PlatformID` binden und Operationen ablehnen, wenn die tatsächliche Plattform-ID abweicht.

3. **Handling bei Abweichung**: Bei erkannter Abweichung muss der Adapter:
   - Ein typisiertes `Unsupported`-Ergebnis mit Ursache "platform identity mismatch" zurückgeben
   - Behebungshinweise bereitstellen (Zielkonfiguration überprüfen)
   - Nächste Aktion vorschlagen (überprüfen, dass der richtige Host ausgewählt ist)
   - **Fail closed**: Niemals mit Operationen auf abweichenden Endpunkten fortfahren

#### Beispielimplementierung

```go
func (a *Adapter) ValidateOwnership(expectedPlatformID string) error {
    actualID := a.platform.PlatformID()
    if actualID != expectedPlatformID {
        return hostplatform.NewUnsupported(
            "endpoint.validate",
            fmt.Sprintf("platform identity mismatch: expected %s but got %s", 
                expectedPlatformID, actualID),
            "verify the target configuration and retry",
            "check that the correct host is selected",
        )
    }
    return nil
}
```

#### Testabdeckung

Adapter müssen Tests einschließen für:
- Identische Plattform-ID akzeptiert Operationen
- Unterschiedliche Plattform-ID lehnt Operationen mit typisiertem Fehler ab
- Leere Plattform-ID lehnt Operationen ab (fail closed)

---

## D2: Effektive Laufzeitkapazität

### Problemstellung

Ressourcenbeobachtungen (Speicher, CPU, Festplatte) werden für Kapazitätsplanung und Scheduling-Entscheidungen verwendet. Veraltete, teilstandige oder ungültige Beobachtungen können zu Folgendem führen:

- Überbelegung von Ressourcen (OOM-Kills oder Throttling verursachend)
- Unterausnutzung verfügbarer Kapazität
- Falsche Scaling-Entscheidungen
- Fehlgeschlagene Deployments wegen angenommenen Kapazitätsmangels

### Spezifikation

Adapter **MÜSSEN** `HostResourceObservations` mit Validierung implementieren:

```go
type HostResourceObservations interface {
    // AvailableMemoryMB returns available memory in megabytes for the host.
    AvailableMemoryMB() int64
    
    // AvailableCPUMillis returns available CPU capacity in millicores.
    AvailableCPUMillis() int64
    
    // DiskAvailableMB returns available disk space in megabytes.
    DiskAvailableMB() int64
}
```

#### Kapazitätsvalidierungsregeln

1. **Aktualität**: Beobachtungen müssen aktuell sein (innerhalb eines definierten Alterungsfensters). Adapter sollten Beobachtungen zeitstempeln und solche ablehnen, die älter als das Fenster sind.

2. **Null versus Nicht verfügbar**: Ein Wert von `0` bedeutet "nicht verfügbar" oder "unbekannt", **nicht** "keine Kapazität verfügbar". Adapter müssen unterscheiden:
   - `> 0`: Gültige Kapazitätsmessung
   - `= 0`: Kapazität unbekannt (frische Beobachtung anfordern)
   - `< 0`: Ungültige Messung (ablehnen und Fehler loggen)

3. **Teilbeobachtungen**: Adapter dürfen teilstandige Beobachtungen zurückgeben (einige Metriken verfügbar, andere nicht). Aufrufer müssen mit teilhaften Daten graceful umgehen:
   - Nicht annehmen, dass fehlende Metriken Null sind
   - Frische Beobachtungen anfordern oder explizit fehlschlagen
   - Dokumentieren, welche Metriken erforderlich versus optional sind

4. **Negative Werte**: Negative Kapazitätswerte sind ungültig und müssen abgelehnt werden:
   ```go
   if obs.AvailableMemoryMB() < 0 {
       return errors.New("invalid negative capacity observation")
   }
   ```

#### Alterungserkennung

Adapter sollten Alterungserkennung implementieren:

```go
type ResourceObservation struct {
    MemoryMB          int64
    CPUMillis         int64
    DiskMB            int64
    Timestamp         time.Time
}

func (o *ResourceObservation) IsStale(maxAge time.Duration) bool {
    return time.Since(o.Timestamp) > maxAge
}

func (o *ResourceObservation) Validate() error {
    if o.MemoryMB < 0 || o.CPUMillis < 0 || o.DiskMB < 0 {
        return errors.New("negative capacity values are invalid")
    }
    return nil
}
```

#### Beispiel: Sicherer Kapazitätscheck

```go
func (a *Adapter) CheckCapacity(required Memory, requiredCPU int64) error {
    obs := a.platform.ObserveResources()
    
    // Check for invalid observations
    if obs.AvailableMemoryMB() < 0 || obs.AvailableCPUMillis() < 0 {
        return hostplatform.NewUnsupported(
            "capacity.validate",
            "invalid negative capacity observation",
            "restart the platform agent or check system health",
            "run diagnostics on the target host",
        )
    }
    
    // Check for unavailable (zero) observations
    if obs.AvailableMemoryMB() == 0 {
        return hostplatform.NewUnsupported(
            "capacity.validate",
            "memory capacity unavailable",
            "wait for fresh observation or check agent status",
            "retry in a few seconds",
        )
    }
    
    // Validate sufficient capacity
    if obs.AvailableMemoryMB() < required.MB {
        return hostplatform.NewUnsupported(
            "capacity.insufficient",
            fmt.Sprintf("insufficient memory: need %d MB, have %d MB",
                required.MB, obs.AvailableMemoryMB()),
            "free up memory or select a larger host",
            "review current resource usage",
        )
    }
    
    return nil
}
```

#### Testabdeckung

Adapter müssen Tests einschließen für:
- Frische, gültige Beobachtungen werden akzeptiert
- Veraltete Beobachtungen werden abgelehnt oder aufgefrischt
- Nullwerte werden als "nicht verfügbar" behandelt, nicht als "keine Kapazität"
- Negative Werte werden mit Fehler abgelehnt
- Teilbeobachtungen werden graceful behandelt

---

## Integration mit dem Host-Plattform-Paket

Beide D1 und D2 integrieren sich mit dem `hostplatform`-Paket:

- **PlatformIdentity**-Schnittstelle liefert Eigentumsvalidierung (D1)
- **HostResourceObservations**-Schnittstelle liefert Kapazitätsvalidierung (D2)
- **Unsupported**-typisiertes Ergebnis liefert strukturierte Fehlerinformationen
- **Capability**-Struktur erlaubt Adaptern, Unterstützungsstatus anzugeben

Adapter sollten diese Schnittstellen verwenden, anstatt plattformspezifische Eigentums- oder Kapazitätslogik direkt zu implementieren.

---

## Architekturwächter

Der Architekturwächter-Test (`internal/hostplatform/architecture_guard_test.go`) erzwingt, dass:

1. Neuer plattformspezifischer Code (GOOS-Checks, `/proc`-Zugriff, Browser-Öffnen) im `hostplatform`-Paket zentralisiert ist
2. Adapter die gemeinsamen Schnittstellen verwenden, anstatt Plattformlogik zu duplizieren
3. Vorhandener Code über eine Allowlist-Ratchet grandfathered ist

Dies verhindert Fragmentierung und sorgt für konsistente Eigentums-/Kapazitätsvalidierung über alle Adapter hinweg.

---

## Call-Site-Klassifikation (aus core-819)

Gemäß [baseharbor-plan core-819](https://github.com/mcpdev80/baseharbor-plan/blob/main/tasks/core-819-architecture-host-interface-guard.md)
werden host-spezifische Call-Sites nach Eigentum klassifiziert:

- **Generic host-platform semantic**: Gemeinsame Schnittstellen in `internal/hostplatform/` (diese Spezifikation)
- **Runtime Provider implementation detail**: Provider-spezifischer Code (z.B. Podman Quadlet `systemctl --user`)
- **Target Access concern**: Target-Enrollment/Node-Management (z.B. `cmd/baha/node.go`)
- **Local presentation/client concern**: CLI/UI-Code (z.B. `cmd/baha/tui_host_resources.go`)
- **Safe portable stdlib behavior**: Keine Abstraktion erforderlich

### D1-Klassifikation: VM-/Endpunkt-Provenienz ohne Rootful-Fallback

D1 gilt für Engine-/VM-Provenienz-Validierung. Gemäß [v0.4.29 Release Notes](https://github.com/mcpdev80/baseharbor-plan/blob/main/releases/v0.4.29.md):

> D1 — beobachtete Engine-Isolation. `vm-isolated` ist eine separat geprüfte Engine-Klassifikation, kein Beweis für Sicherheitsäquivalenz zu Rootless. Beobachtetes Privileg und Ausführungsstandort als getrennte Fakten beibehalten. Positives Evidence verlangen, dass der ausgewählte Endpunkt zur ausgewählten laufenden VM/Maschine, ihrem Eigentümer und ihrer Zugrenz gehört; ein Kontextname, Executable, Socket-Pfad, Darwin-Host oder gemeldeter Rootful-Status allein ist unzureichend. Abweichung oder unbekannte Provenienz ergibt eine typisierte Diagnose, nie einen Rückfall auf einen priviligierten Host-Daemon.

**Implementierungs-Eigentum**: `internal/hostplatform/PlatformIdentity`-Schnittstelle liefert den Vertrag;
einzelne Runtime-Adapter (Docker, Podman, Kubernetes) implementieren die Validierungslogik.

**Negative Tests erforderlich** (gemäß Karte 0429-002 Abnahme):
- Unbekanntes VM-Eigentum (leere PlatformID) → fail closed
- Endpunkt-Abweichung (falsche PlatformID) → typisierter `Unsupported`-Fehler
- Rootful-Fallback-Ablehnung bei unbekannter Provenienz → explizite typisierte Diagnose

### D2-Klassifikation: Engine-/VM-Kapazität mit Quelle/Zeitstempel/Limits/Qualität

D2 gilt für effektive Laufzeitkapazitäts-Beobachtungen. Gemäß [v0.4.29 Release Notes](https://github.com/mcpdev80/baseharbor-plan/blob/main/releases/v0.4.29.md):

> D2 — effektive Laufzeitkapazität. Kapazitäts-Evidence identifiziert die ausgewählte Engine/VM, Quelle, Zeitstempel, anwendbare Limits und Qualität (gemessen/geschätzt/unbekannt). Physischer-Host-RAM ist nicht effektive Laufzeitkapazität. `MemTotal` ist Kapazität, nicht verfügbarer Speicher; `MemFree` allein ist nicht `MemAvailable`. `VM MemTotal − sum(docker stats)` ist eine Teilschätzung und darf allein nicht SAFE etablieren. Nicht-mutierende Beobachtungen von runtime-sichtbarem verfügbarem Speicher/Duck und Limits bevorzugen; Unsicherheit melden; fehlende Evidence nie in sichere Zulassung verwandeln.

**Implementierungs-Eigentum**: `internal/hostplatform/HostResourceObservations`-Schnittstelle liefert
die generische Host-Eigenschaft (ohne VM-Budget-Kopplung); Runtime-/Engine-Beobachter liefern
ausgewählte Runtime-/VM-Evidence mit Quelle, Zeitstempel und Qualitäts-Metadaten.

**Negative Tests erforderlich** (gemäß Karte 0429-002 Abnahme):
- Veraltete Kapazität (Nullwerte) → als "unbekannt" behandelt, nicht als "keine Kapazität"
- Negative Kapazitätswerte → fail closed mit typisiertem Fehler
- Teilbeobachtungen → Aufrufer müssen jede Metrik unabhängig prüfen

---

## Referenzen

- [Host Platform Interfaces](https://github.com/mcpdev80/baseharbor/blob/HEAD/internal/hostplatform/host.go)
- [Capability Result Types](https://github.com/mcpdev80/baseharbor/blob/HEAD/internal/hostplatform/capability.go)
- [Architecture Guard Test](https://github.com/mcpdev80/baseharbor/blob/HEAD/internal/hostplatform/architecture_guard_test.go)
- [Contract Tests](https://github.com/mcpdev80/baseharbor/blob/HEAD/internal/hostplatform/contract_test.go)
- [core-819 Aufgabe](https://github.com/mcpdev80/baseharbor-plan/blob/main/tasks/core-819-architecture-host-interface-guard.md)
- [v0.4.29 Release Scope](https://github.com/mcpdev80/baseharbor-plan/blob/main/releases/v0.4.29.md)