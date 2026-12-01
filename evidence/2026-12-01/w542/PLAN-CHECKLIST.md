# 0428-322 / Hunt H-V45 F3 — PLAN-Checkliste (w542)

## Ziel
0428-322 Owner-Entscheidung umsetzen: `baha app exec` übergibt den Child-Exit-Code
unverändert weiter (auch 1 und 2); Kommentar in `cmd/baha/app_exec.go` korrigieren,
kanonischer `app exec`-Abschnitt in `docs/reference/cli.md` ergänzen, Regression für
Child exit 2 hinzufügen.

## Write-Set (Luna, verbindlich eng)
- cmd/baha/app_exec.go — Kommentar zur Exit-Code-Übergabe (1/2) korrigieren
- docs/reference/cli.md — ausschließlich der `app exec`-Abschnitt ergänzen (Shared-Doc mit 0428-321 koordiniert)
- cmd/baha/app_interact_test.go — Regression `TestGuidedExecExit2Passthrough` (Child exit 2)
- KEIN `.github/**`/ci.yml, KEINE Workflow-/Matrix-/Gate-Routing-Änderung
- KEINE Änderung an Consent/Auth/Presented-double-render-Guard/F10
- KEINE Änderung an machine-contract-Membership (docs/reference/cli-machine-coverage.md:27 bleibt excluded)

## Schritte
- [x] Realitätsabgleich: PR #1930 OPEN, develop-base, Head 0e467fceec; #1906 bei 7765125bd
- [x] Isolierter Branch/Worktree off origin/develop (w542-0428-322-exitcode-wt)
- [x] Kommentar in cmd/baha/app_exec.go auf 0428-322-Wortlaut korrigiert
- [x] docs/reference/cli.md: `## app exec exit-status contract` ergänzt
- [x] Regression TestGuidedExecExit2Passthrough (Child exit 2) hinzugefügt
- [x] gofmt / go build / go vet / go test -c lokal sauber
- [x] Branch auf origin gepushed, PR #1930 erstellt (base develop)
- [x] Hosted CI (ci.yml) am exakten Head 0e467fceec gestartet, Beobachtung läuft

## Repo-Rule-Compliance
- Kein Force-Push / Cherry-Pick / Subagenten (AGENTS 4.8)
- Scope nur die drei Write-Set-Dateien
- Lokale Tests vermidet (nur Prechecks format/vet/build/compile)
- Hosted-only Test-Ausführung; Run-IDs werden über Flash beobachtet
