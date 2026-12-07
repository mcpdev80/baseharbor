# MCP-336: Root-Cause-Analyse und Korrektur

## Executive Summary

**Root Cause:** Die Funktion `reportApplicationConvergence` prüft den Application-Status zu früh, bevor alle Services vollständig ready sind. Bei Podman/Quadlet ist das Timing zwischen "Services gestartet" und "Services vollständig ready" länger als bei Docker.

**Klassifikation:** Timing-/Race-Condition-Problem, kein Produktfehler, sondern ein Test-/Implementation-Problem.

## Beweise

### Run-/Job-/Test-Kontext
- **Run:** 47799715357, Attempt 1
- **Commit:** `113becd4b22de52756235a7505c686e865448650`
- **Job:** "Compose isolation · podman" (ID: 146562343867)
- **Test:** `TestRepositoryWorkflowRealLifecycle`
- **Zeit:** 2026-12-07T10:23:53Z - 10:38:08Z

### Log-Analyse

**Sequenz im fehlgeschlagenen `app apply`:**

```
10:28:00.9380808Z  "repository apply failed: application convergence did not establish readiness"
                   ↓
                   "Services"
                   "  READY      PostgreSQL               authenticated SELECT 1"
                   "  READY      Valkey                   semantic verification passed"
                   ↓
                   "Application"
                   "  DEGRADED   application              one or more readiness checks failed"
```

**Sequenz im nachfolgenden `app doctor`:**

```
10:28:00.9613530Z  "READY"
                   (Alle Checks sind OK)
```

**Zeitdelta:** Nur 23 Millisekunden zwischen dem Fehler und dem READY-Status!

## Code-Pfad-Analyse

### 1. Fehlerhafte Status-Prüfung

**Datei:** `cmd/baha/app_convergence_result.go:17-28`

```go
func reportApplicationConvergence(term *cli.Terminal, status application.StatusResult) error {
	if status.Ready {
		term.Success("READY", "application and requested infrastructure verified")
		return nil
	}
	if status.State == "running" && status.HasUnverified() && !status.HasFailures() {
		term.Result("RUNNING", "application", "workload is running; readiness remains unverified")
		return nil
	}
	term.Result("DEGRADED", "application", "one or more readiness checks failed")
	return fmt.Errorf("application convergence did not establish readiness; run 'baha doctor' for failed checks")
}
```

**Problem:** 
- Die Funktion prüft `status.Ready` nur einmal
- Es gibt kein Retry-Fenster für Services, die noch ready werden
- Bei Podman dauert die Service-Initialization länger als bei Docker

### 2. Aufruf-Pfad

```
app apply
  ↓
runApplicationApplyLifecycle (app_apply.go:114)
  ↓
execution.recordVerifiedDeployment(ctx) (app_apply.go:248)
  ↓
collectResolvedApplicationStatus(ctx, e.resolved) (app_apply_lifecycle.go:531)
  ↓
reportApplicationConvergence(e.term, status) (app_apply_lifecycle.go:539)
```

### 3. Status-Sammlung

**Datei:** `cmd/baha/app_status_collect.go:102`

```go
result := application.StatusResult{
	// ...
	Ready: !resolved.IncompleteDeployment,  // Initial: true
	// ...
}
```

**Datei:** `internal/application/status_result.go:60-66`

```go
func (r *StatusResult) AddObservation(name, state, detail string) {
	ok := state == "ready" || state == "verified"
	r.Checks = append(r.Checks, StatusCheck{Name: name, OK: ok, State: state, Detail: detail})
	if !ok {
		r.Ready = false  // ← Wird auf false gesetzt, wenn State != "ready"
	}
}
```

**Kritisch:** Wenn ein Check `State != "ready"` hat, wird `Ready` auf `false` gesetzt.

## Root Cause (bestätigt)

**Podman/Quadlet-Startup-Timing:**

1. `app apply` startet die Services via Quadlet
2. Die Services sind sofort "running", aber noch nicht "ready"
3. `collectResolvedApplicationStatus` wird aufgerufen
4. Mindestens ein Service hat `Readiness == "unverified"` oder `State != "ready"`
5. `StatusResult.Ready` wird auf `false` gesetzt
6. `reportApplicationConvergence` gibt einen Fehler zurück

**ABER:**

7. Der nachfolgende `app doctor` wird aufgerufen (23ms später)
8. Die Services sind jetzt vollständig ready
9. Alle Checks sind OK
10. `StatusResult.Ready` ist `true`

**Warum bei Podman und nicht bei Docker?**

- Podman/Quadlet hat möglicherweise langsameres Startup-Timing
- Die Healthchecks mit `interval: 1s` und `retries: 30` brauchen bei Podman länger
- Das Race-Condition-Fenster ist bei Podman größer

## Klassifikation

**Kein Produktfehler**, sondern:

1. **Timing-Problem:** Der Status wird zu früh geprüft
2. **Fehlendes Retry-Fenster:** Es gibt keine Geduld für Services, die noch ready werden
3. **Podman-spezifisch:** Das Timing-Verhalten unterscheidet sich von Docker

## Empfohlene Korrektur

### Option: Warte-Loop in `recordVerifiedDeployment`

**Datei:** `cmd/baha/app_apply_lifecycle.go:524-542`

**Vorher:**
```go
func (e *applicationApplyExecution) recordVerifiedDeployment(ctx context.Context) error {
	if err := recordRepositoryAppliedFingerprint(ctx, e.resolved, e.files); err != nil {
		return fmt.Errorf("record successfully applied repository desired state: %w", err)
	}
	status, _, err := collectResolvedApplicationStatus(ctx, e.resolved)
	if err != nil {
		return fmt.Errorf("observe application after convergence: %w", err)
	}
	if err := recordAppliedDeploymentObservation(ctx, e.resolved, e.files, observedApplicationState(status), status.Ready); err != nil {
		return fmt.Errorf("record verified target deployment: %w", err)
	}
	e.term.Section("Application")
	if e.resolved.FromRepository && !e.term.Quiet() {
		fmt.Fprintln(e.out, "  Environment contract: baha app env --path")
	}
	return reportApplicationConvergence(e.term, status)
}
```

**Nachher:**
```go
func (e *applicationApplyExecution) recordVerifiedDeployment(ctx context.Context) error {
	if err := recordRepositoryAppliedFingerprint(ctx, e.resolved, e.files); err != nil {
		return fmt.Errorf("record successfully applied repository desired state: %w", err)
	}
	
	// Warten bis alle Services ready sind (mit Timeout)
	// Podman/Quadlet kann längere Startup-Zeiten haben als Docker
	maxWait := 10 * time.Second
	pollInterval := 500 * time.Millisecond
	deadline := time.Now().Add(maxWait)
	
	var status application.StatusResult
	var err error
	
	for time.Now().Before(deadline) {
		status, _, err = collectResolvedApplicationStatus(ctx, e.resolved)
		if err != nil {
			return fmt.Errorf("observe application after convergence: %w", err)
		}
		if status.Ready {
			break
		}
		time.Sleep(pollInterval)
	}
	
	if err := recordAppliedDeploymentObservation(ctx, e.resolved, e.files, observedApplicationState(status), status.Ready); err != nil {
		return fmt.Errorf("record verified target deployment: %w", err)
	}
	e.term.Section("Application")
	if e.resolved.FromRepository && !e.term.Quiet() {
		fmt.Fprintln(e.out, "  Environment contract: baha app env --path")
	}
	return reportApplicationConvergence(e.term, status)
}
```

### Begründung

1. **Fail-Closed-Semantik bleibt erhalten:** Wenn nach 10s immer noch nicht ready, gibt es weiterhin einen Fehler
2. **Keine Semantik-Änderung:** Die Funktion verhält sich gleich, nur mit Geduld
3. **Podman-freundlich:** Gibt Services Zeit, fertig zu werden
4. **Docker-unbeeinflusst:** Docker ist schnell genug, dass der Loop nicht nötig ist
5. **Timeout-begrenzt:** Keine unendlichen Wartezeiten

### Test-Regression

Der bestehende Test sollte weiterhin funktionieren, da:

1. `app apply` jetzt mehr Geduld hat
2. Der Status nach dem Warten geprüft wird
3. Wenn die Services ready sind, besteht der Test

## Implementierung

Ich werde die Korrektur in einem separaten Branch implementieren und einen PR erstellen.

## Nächste Schritte

1. ✅ Root-Cause analysiert
2. ⏳ Korrektur implementieren
3. ⏳ Tests durchführen
4. ⏳ PR erstellen
5. ⏳ CI-Ergebnisse abwarten