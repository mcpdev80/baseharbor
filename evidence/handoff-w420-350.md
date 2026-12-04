# HANDOFF — lane w420-0428-350-danglinggc

## Status: BLOCKED (external dependency), working tree clean and scoped

### Was erledigt ist (disjunkt, committed + pushed)
- **`internal/application/provider_registry.go`**: Binding-GC im Reconciliation-Seam
  (`releaseManagedBindingsPreservingInstances` ruft `collectDanglingBindings`):
  wirft Bindings weg, deren `ProviderInstanceID` auf keine Instanz verweist oder
  deren Deployment-Identität keinen Target-Record hat (ListDeployments). Bindings
  liveer Apps unverändert. Binding-only, keine Instanz-/Provider-Rückgabe.
- **`internal/application/provider_registry_test.go`**: additiv
  `TestReconcileGarbageCollectsDanglingBindings` (package internal/application),
  am Dateiende, keine Shared-Hunks.
- **`evidence/akte.md`**: Claim-/Sequenz-Protokoll + Regression-Baseline.
- Lokal: `go build` OK, `go vet` OK, `TestReconcileGarbageCollectsDanglingBindings` PASS.
- Regression: `internal/application` = 13 pre-existing failures, **identisch auf
  develop und meinem Branch** — MEINE AENDERUNG fuehrt KEINE neuen Fehlschlaege ein.

### Remote HEAD: 3a2b32710 · Branch lane-0428-350-danglinggc

## Warum #1903 „Candidate-added checks" bleibt ROT (dokaviert, kein Skip)
Der Classifier/Classifier-Zuordnung für `internal/application/provider_registry.go`
und `provider_registry_test.go` ist **alleiniges Eigentum von w417 / #1901**.
Luna h439/h441: in #1903 weder `scripts/pr-gate-coverage.json` noch
`pr-gate-plan.py` aendern; die drei shared Dateien (#1901-Hunke) sind bis zum
Landing von #1901 auf develop gesperrt (Sparks-Regel).

## Nächster Schritt (nach #1901-Landing auf develop)
1. `git merge origin/develop` + normaler Push (KEIN Force).
2. Nur die zwei #1903-Pfade additiv in `pr-gate-coverage.json` ergaenzen
   (Duplik-Check gegen die #1901-Zeilen — kein Duplikat, kein Planner-Edit).
3. Notwendige Tests integrieren, volle Pflicht-CI am exakten Head bis terminal.

## Owner-Befunde — NICHT anfassen
- `PR · Affected Go packages`: `TestEndToEndInstalledZshAndFishWrappers` = Zell-Umstandsfehl (zsh im Runner fehlt).
- `ci-executor-tests`: Owner-Befund, keine meine Nacharbeit.
