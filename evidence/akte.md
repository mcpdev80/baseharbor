# Akte 0428-350 · lane w420-0428-350-danglinggc

## Auftrag
Karte 0428-350 (`t-20261125-hunt47-deleted-deployment-dangling-binding`):
Binding-GC im Reconciliation-Seam (`internal/application/provider_registry.go`).
Branch `lane-0428-350-danglinggc` (aus `origin/develop`), isolierter Worktree.

## Claim- und Sequenz-Protokoll (bindend, Luna h437/h439/h441 + Flash)
1. **JETZT (disjunkt):** ausschliesslich interne Arbeit an
   `internal/application/provider_registry.go`.
2. **GESPERRT bis #1901 auf develop ist:**
   - `scripts/pr-gate-coverage.json` (Katalog/Classifier-Owner = w417, #1901)
   - `internal/capability/registry.go` (Shared mit w417, Sparks-Regel)
   - `internal/application/provider_registry_test.go` (Shared mit w417)
   Keine Katalog-, Planner- oder Classifier-Zeilen in #1903 (kein Duplikat der
   #1901-Zeilen, kein Planner-/pr-gate-plan.py-Edit).
3. **NACH #1901-Landing auf develop:** `git merge origin/develop` + normaler Push;
   DANN nur die zwei #1903-Pfade (`provider_registry.go` +
   `provider_registry_test.go`) additiv im Katalog ergaenzen (Duplik-Check gegen
   #1901-Zeilen), notwendige Tests integrieren, volle Pflicht-CI am exakten Head
   abwarten.

## Current state (Stand)
- Remote HEAD: `8d7fbaf4a` (revert of the earlier catalog commit → null Katalog-Delta von mir).
- Disjunkt geaendert vom develop-Head: `internal/application/provider_registry.go`.
- Additiv im Test: `TestReconcileGarbageCollectsDanglingBindings`
  (package `internal/application`) — rein additiv am Dateiende, keine Shared-Hunks.
- Lokal: `go build ./internal/application/` OK, `go vet` OK,
  `TestReconcileGarbageCollectsDanglingBindings` PASS.

## Offene Gate-Abhaenglichkeit
- **`PR · Candidate-added checks` bleibt ROT** bis #1901 die Pfad-/Routing-Regel
  fuer `internal/application/provider_registry.go` + `provider_registry_test.go`
  auf develop landet (Classifier/Classifier-Zuordnung = w417). Kein Skip.
- **`PR · Affected Go packages`** `TestEndToEndInstalledZshAndFishWrappers`
  (zsh im Runner fehlt) = Zell-Umstandsfehl (Owner-Diagnose), kein Produktbug.
- **`ci-executor-tests`** = Owner-Befund, nicht meine Nacharbeit.

## Keinesfalls anfassen (Owner-Befunde)
- zsh/fish Wrapper-Test in `PR · Affected Go packages`.
- `ci-executor-tests`.
- Jegliche Katalog-/Planner-/Classifier-Zeilen bis #1901.
