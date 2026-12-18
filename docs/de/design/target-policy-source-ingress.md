# Ziel-Richtlinien-Quellen-/Artefakt-Design (0429-016)

**Status:** Nur Design. Keine Implementierung. Karte bleibt geplant und wartet auf den v0.4.29 release-start intake.  
**Release:** v0.4.29  
**Abhängig von:** [t-20261017-release-0-4-29-updates](https://github.com/mcpdev80/baseharbor-plan/blob/main/tasks/t-20261017-release-0-4-29-updates.md)  
**Design-Einfluss:** Erhaltener Branch-Head [`28842990d8fe86cc9090b1867c6b503b57adccdc`](https://github.com/mcpdev80/baseharbor/commit/28842990d8fe86cc9090b1867c6b503b57adccdc) auf `lane/0427-186-target-policy-presets`.  
**Early-Flag:** `early=true` dokumentiert Owner-Absicht, dieses Design nach der Voraussetzung nach vorne zu ziehen.

## 1. Ziel

Die Quellenzufluss- und Artefakt-Bestätigungsverträge definieren, die benötigt werden, bevor anpassbare Ziel-Richtlinien-Voreinstellungen sicher implementiert werden können. Der Apply-Pfad muss **verifizierte Fakten** an die Richtlinienauswertung weitergeben; `EvaluateDeploymentAdmission(policy, nil)` ist **kein** akzeptabler Vertrag.

## 2. Autoritative Quellen für Richtlinienfakten

### 2.1 Current-Candidate-Bindung

Der Apply-Pfad bindet an einen **aktuellen Kandidaten**, identifiziert durch:

- **Anwendungsidentität** (`applicationID`): die kanonische Anwendungs-ID des aufgelösten Manifests.
- **Bereitstellungsidentität** (`DeploymentIdentity`): die eigümerverifizierte Zielbereitstellungsidentität (Anwendung + Ziel + Bereitstellungs-ID).
- **Kandidatenzustimmungs-Digest** (`CandidateConsent.Digest`): der kanonische Inhalt-Hash der validierten Kandidatenübermittlung, der die genauen Kandidateninhalte bindet.

Eine Richtlinienauswertung ist nur für den **exakten Kandidaten** gültig, dessen Zustimmungs-Digest mit dem gebundenen Zustimmungs-Digest des Bereitstellungsdatensatzes übereinstimmt. Ein veralteter oder nicht gebundener Kandidat schlägt fehl (fail closed).

### 2.2 Ziel-Branch

**Autoritative Quelle:** Core-eigenes Repository-Checkout am Apply-Chokepoint.

- Der Core verifiziert den Checkout-Branch des gepinnten Git-Kandidaten aus dem verifizierten Commit.
- Der Branch ist **niemals** eine Workstation-gelieferte Behauptung.
- Die Branch-Identität wird in der unveränderlichen Provenienz als `Branch` aufgezeichnet und ist nur vertrauenswürdig, wenn `SourceVerified=true`.
- **Aktualität:** Der Branch spiegelt den exakten Commit wider, den der Core materialisiert hat; er ist für diesen Kandidaten unveränderlich.

**Verhaltensweise bei der Verifizierung:**
- `CommitVerified=true` nur, wenn der Core den gestuften Kandidaten auf einen Quell-Commit verifiziert hat.
- `Dirty=false` nur, wenn die verifizierte Core-Materialisierung einen sauberen Baum meldet (gepinnter Git-Kandidat).
- Der Auswerter prüft `policy.AllowsBranch(proof.branch)` gegen den verifizierten Branch, niemals gegen eine Client-gelieferte Behauptung.

### 2.3 Remote

**Autoritative Quelle:** Der Origin des Core-eigenen Repository-Checkouts, verifiziert gegen den deklarierten Remote vor dem Binden.

- `RemoteCommitVerified=true` nur, wenn der Core verifiziert hat, dass der Commit des gestuften Kandidaten zum deklarierten Remote gehört.
- Der Origin des Core-Checkouts wird gegen die konfigurierte Remote-URL des Ziels authentifiziert, bevor der Kandidaten gebunden wird.
- **Aktualität:** Die Remote-Verifizierung ist an den exakten Kandidaten-Digest gebunden; ein anderer Commit oder Remote schlägt fehl.

**Verhaltensweise bei der Verifizierung:**
- Der Auswerter prüft `proof.remoteCommitVerified`, wenn `policy.RequireRemoteCommit=true`.
- Ein nicht verifizierter Remote liefert `ImmutableProvenance{}`, und der Auswerter schlägt für restriktive Richtlinien fehl.

### 2.4 Image-Digest

**Autoritative Quelle:** Core-verifizierter OCI-Image-Digest des gelieferten Artefakts.

- `ImageDigestVerified=true` nur, wenn der Core den OCI-Image-Digest verifiziert hat.
- Für OCI-Quellen materialisiert der Core das Image und berechnet seinen Digest.
- Für Repository-Quellen wird der Image-Digest während des Lieferungs-/Materialisierungsschritts verifiziert.
- **Aktualität:** Der Digest ist an den exakten Kandidaten gebunden; ein anderes Artefakt liefert einen anderen Digest und schlägt fehl.

**Verhaltensweise bei der Verifizierung:**
- Der Auswerter prüft `proof.imageDigestVerified`, wenn `policy.RequireImageDigest=true`.
- Ein nicht verifizierter oder fehlender Digest liefert `ImmutableProvenance{}`, und der Auswerter schlägt fehl.

### 2.5 Genehmigung

**Autoritative Quelle:** Core-verifizierte Operator-Autorisierung.

- `ApprovalVerified=true` nur, wenn der Core die Operator-Autorisierung verifiziert hat, die die Zielrichtlinie erfordert.
- Die Genehmigung ist an den exakten Kandidaten-Zustimmungs-Digest gebunden.
- **Aktualität:** Die Genehmigung ist zeitlich an den Kandidaten gebunden; eine veraltete Genehmigung schlägt fehl.

**Verhaltensweise bei der Verifizierung:**
- Der Auswerter prüft `proof.approvalVerified`, wenn `policy.RequireApproval=true`.
- `ConfirmApproved()` wird nur aufgerufen, nachdem der Core die Genehmigung verifiziert hat; sie wird nie aus einem Client-Payload zusammengesetzt.

## 3. Beleg- und Bestätigungsgrenze

### 3.1 ImmutableProvenance (Quellmodell)

Die `ImmutableProvenance`-Struktur ist die Core-eigene, nicht fälschbare Ansicht der Quelle, gegen die die Bereitstellungsrichtlinie ausgewertet wird. Ihre Felder sind **privat** für das deployment-Paket und dürfen niemals aus einem Workstation-, API- oder MCP-Payload zusammengesetzt werden.

**Felder:**
- `SourceVerified`: true nur, wenn der Core die exakten Kandidatenbytes materialisiert und authentifiziert hat.
- `Branch`: der verifizierte Checkout-Branch des gestuften Kandidaten (leer, bis verifiziert).
- `Dirty`: true nur, wenn die verifizierte Core-Materialisierung nicht committete Inhalte meldet.
- `CommitVerified`: true nur, wenn der Core verifiziert hat, dass der gestufte Kandidaten-Commit auf einen Quell-Commit zeigt.
- `RemoteCommitVerified`: true nur, wenn der Core verifiziert hat, dass der Commit des gestuften Kandidaten zum deklarierten Remote gehört.
- `ImageDigestVerified`: true nur, wenn der Core den OCI-Image-Digest verifiziert hat.
- `ApprovalVerified`: true nur, wenn der Core die Operator-Autorisierung verifiziert hat.

**Grenzregeln:**
1. **Client-Metadaten niemals vertrauen:** Die Provenienz wird nur aus Core-eigenen Quellfakten am Apply-Chokepoint aufgebaut.
2. **Fehlertoleranz (fail closed):** Eine nicht gebundene Identität, ein fehlender verifizierter Digest oder eine unbekannte Quellart liefern eine nil `*ImmutableProvenance`, und der Auswerter schlägt für jede restriktive Richtlinie fehl.
3. **Eindeutige Konstruktion:** Die Provenienz wird über `FromVerifiedCandidate()` oder `AdmissionEvidenceForRemoteApply()` konstruiert, die nur Core-verifizierte Quellfakten akzeptieren. Es gibt keinen öffentlichen Setter für die privaten Felder.
4. **Einziger Einstiegspunkt:** Produkt-Admission-Pfade verwenden `AdmissionEvidenceForApplyingMutation()` oder `AdmissionEvidenceForRemoteApply()` als einzige Provenienzquelle.

### 3.2 DeploymentAdmissionEvidence (Eingabe für den Richtlinienauswerter)

Die `DeploymentAdmissionEvidence`-Struktur ist der Adapter mit privaten Feldern, den der Richtlinienauswerter konsumiert. Ihre Felder sind absichtlich privat: ein CLI/API/MCP-JSON-Payload darf diesen Beweis niemals erfinden.

**Abbildung von ImmutableProvenance:**
- `sourceVerified` ← `ImmutableProvenance.SourceVerified`
- `branch` ← `ImmutableProvenance.Branch`
- `dirty` ← `ImmutableProvenance.Dirty`
- `commitVerified` ← `ImmutableProvenance.CommitVerified`
- `remoteCommitVerified` ← `ImmutableProvenance.RemoteCommitVerified`
- `imageDigestVerified` ← `ImmutableProvenance.ImageDigestVerified`
- `approvalVerified` ← `ImmutableProvenance.ApprovalVerified`

**Grenze:** Eine quell-unverifizierte Provenienz liefert einen nil-Evidence-Zeiger, sodass der Auswerter weiterhin fehlschlägt.

### 3.3 DeploymentRecord.Source (Persistierte Quellfakten)

Das Feld `DeploymentRecord.Source` persistiert die Core-berechneten Quellfakten für den angewendeten Kandidaten:

- `Kind`: "repository" oder "oci".
- `Repository`: der Core-eigene Repository-Wurzelverzeichnis (für Repository-Quellen).
- `Manifest`: der Manifest-Pfad (für Repository-Quellen).
- `Revision`: der Core-berechnete Inhalt-Hash der verifizierten Quelle (der Kandidaten-Digest).
- `Digest`: der Kandidaten-Digest (gleich `Revision` für Repository-Quellen).

**Schreibgrenze:**
- Der Datensatz wird nur geschrieben, nachdem der Core die Quelle verifiziert und an die Bereitstellungsidentität gebunden hat.
- Der `Digest` ist der Core-berechnete Inhalt-Hash, niemals ein Client-gelieferter Wert.
- Der Datensatz ist eigümerverifiziert: nur der Core-Installations-eigentümers des Ziels darf ihn schreiben.

**Liesegrenze:**
- Der Remote-Apply-Pfad lädt den eigümerverifizierten Bereitstellungsdatensatz vorab und lässt ihn aus seiner verifizierten Quelle zu.
- Ein fehlender Datensatz (ein frischer Apply, der noch keinen ausstehenden Datensatz gebunden hat) liefert nil Evidence, und ein restriktives Ziel schlägt fehl.
- Das `Consent`-Feld des Datensatzes bindet die exakte Kandidatenübermittlung; eine veraltete oder abweichende Zustimmung schlägt fehl.

### 3.4 CandidateConsent (Operator-Bestätigung)

Die `CandidateConsent`-Struktur bindet die Operator-/Automatisierungszustimmung an die exakte validierte Kandidatenübermittlung:

- `By`: die Operator-Identität.
- `At`: der Zeitstempel der Zustimmung.
- `Digest`: der kanonische Inhalt-Hash der Kandidatenübermittlung.

**Grenze:**
- Die Zustimmung wird vom Core verifiziert, bevor der Kandidaten angewendet wird.
- Der Zustimmungs-Digest bindet die genauen Übermittlungsinhalte; jede Änderung am Kandidaten invalidisiert die Zustimmung.
- Die Zustimmung ist additiv und nil für Datensätze, die vor diesem Feld geschrieben wurden; wiederhergestellte oder nur beobachtete Datensätze werden nie gegen sie re-validiert.

## 4. Lese-/Schreib-Verschlüsselung und Zugriffsumfang für Voreinstellungen

### 4.1 Lesenscope von Richtlinien-Voreinstellungen

Richtlinien-Voreinstellungen (development, test, staging, production, custom) sind **bearbeitbare Startwerte** im Eigentum des Ziels. Sie werden am Apply-Chokepoint gelesen, um zu bestimmen, welche Einschränkungen gelten.

**Zugriffsumfang:**
- Voreinstellungen werden in der Konfiguration des Ziels persistiert und sind nur für den Core-Installations-eigentümers des Ziels lesbar.
- Eine Voreinstellung ist informativ: nur die persistierten Werte, niemals ein Zielname, bestimmen die Einschränkungen.
- Voreinstellungen werden nur auf Syntax validiert; Branch- und Provenienzprüfungen müssen im Core-eigenen, autorisierten Kandidaten-Admissionspfad ausgeführt werden.

**Verschlüsselung:**
- Richtlinien-Voreinstellungen werden im Zustandsverzeichnis des Ziels gespeichert, das durch den Zugriffsumfang des Installations-eigentümers geschützt ist.
- Das Zustandsverzeichnis wird at rest verschlüsselt, wenn das Speicherbackend des Ziels dies unterstützt (z. B. verschlüsseltes Dateisystem, verschlüsseltes Volume).
- Der Core überträgt keine Richtlinien-Voreinstellungen über das Netzwerk; sie werden lokal am Apply-Chokepoint ausgewertet.

### 4.2 Schreibscope von Richtlinien-Voreinstellungen

Richtlinien-Voreinstellungen werden über den Konfigurationsverwaltungspfad des Ziels geschrieben:

- **Nur-Eigentümerschreibzugriff:** Nur der Core-Installations-eigentümers des Ziels darf eine Richtlinien-Voreinstellung schreiben oder ändern.
- **Audit-Protokollierung:** Änderungen an Richtlinien-Voreinstellungen werden im Audit-Protokoll des Ziels mit der Operator-Identität und dem Zeitstempel aufgezeichnet.
- **Validierung:** Voreinstellungen werden vor der Persistierung auf Syntax validiert; ungültige Voreinstellungen werden abgelehnt.

**Kein Schreibzugriff aus dem Apply-Pfad:** Der Apply-Pfad schreibt oder ändert **niemals** eine Richtlinien-Voreinstellung. Er liest nur die persistierte Richtlinie, um die Zulassung zu bewerten.

### 4.3 Schreibscope von ImmutableProvenance

Die `ImmutableProvenance` und `DeploymentAdmissionEvidence` werden **niemals persistiert**. Sie werden beim Apply-Chokepoint im Speicher konstruiert und nach der Zulassungsprüfung verworfen.

**Schreibgrenze:**
- Die Provenienz wird nur aus Core-eigenen Quellfakten konstruiert.
- Es gibt keine öffentliche API, um die Provenienz zu schreiben oder zu ändern; sie wird über `FromVerifiedCandidate()` oder die Admission-Evidence-Adapter aufgebaut.
- Die Provenienz wird nie über das Netzwerk übertragen; sie wird lokal ausgewertet.

### 4.4 Schreibscope von DeploymentRecord

Der `DeploymentRecord` wird im Zustandsverzeichnis des Ziels persistiert und an die Bereitstellungsidentität gebunden.

**Schreibgrenze:**
- Der Datensatz wird nur geschrieben, nachdem der Core die Quelle verifiziert und an die Bereitstellungsidentität gebunden hat.
- Der Datensatz ist eigümerverifiziert: nur der Core-Installations-eigentümers des Ziels darf ihn schreiben.
- Das `Consent`-Feld des Datensatzes wird nur geschrieben, nachdem der Core die Operator-Zustimmung verifiziert hat.

**Liesegrenze:**
- Der Datensatz ist nur für den Core-Installations-eigentümers des Ziels lesbar.
- Der Remote-Apply-Pfad lädt den Datensatz vorab und lässt ihn aus seiner verifizierten Quelle zu.
- Ein Datensatz mit veralteter oder abweichender Zustimmung schlägt fehl.

## 5. Verifizierungsverhalten im Apply-Pfad

### 5.1 Lokaler Apply-Pfad

Der lokale Apply-Pfad (z. B. `baha app apply`) verifiziert die Quelle am Apply-Chokepoint:

1. **Kandidaten auflösen:** Der Core löst den Kandidaten aus der Repository- oder OCI-Quelle auf.
2. **Quelle verifizieren:** Der Core materialisiert und authentifiziert die exakten Kandidatenbytes.
3. **Provenienz aufbauen:** Der Core baut `ImmutableProvenance` aus den verifizierten Quellfakten.
4. **Zulassung bewerten:** Der Core bewertet die Richtlinie des Ziels gegen die Provenienz über `EvaluateDeploymentAdmission(policy, evidence)`.
5. **Fehlertoleranz:** Wenn die Richtlinie einen Beweis erfordert und die Provenienz nil oder nicht verifiziert ist, schlägt der Apply fehl.

**Wichtiger Punkt:** Der lokale Apply-Pfad akzeptiert **niemals** einen Client-gelieferten Beweis. Die Provenienz wird nur aus Core-eigenen Quellfakten aufgebaut.

### 5.2 Remote-Apply-Pfad

Der Remote-Apply-Pfad (z. B. `baha app remote apply`) lädt den eigümerverifizierten Bereitstellungsdatensatz vorab:

1. **Datensatz laden:** Der Core lädt den eigümerverifizierten `DeploymentRecord` für die aufgelöste Bereitstellungsidentität.
2. **Evidence aufbauen:** Der Core baut Admission-Evidence aus der verifizierten Quelle des Datensatzes über `AdmissionEvidenceForRemoteApply()`.
3. **Zulassung bewerten:** Der Core bewertet die Richtlinie des Ziels gegen die Evidence über `EvaluateDeploymentAdmission(policy, evidence)`.
4. **Fehlertoleranz:** Wenn der Datensatz fehlt, nicht gebunden ist oder die Quelle nicht verifizierbar ist, schlägt der Apply fehl.

**Wichtiger Punkt:** Der Remote-Apply-Pfad vertraut **niemals** Client-Metadaten. Die Evidence wird nur aus den Core-eigenen Quellfakten des eigümerverifizierten Datensatzes aufgebaut.

### 5.3 Aktualität und Current-Candidate-Bindung

Die Provenienz ist an den **exakten Kandidaten** gebunden, dessen Zustimmungs-Digest mit dem gebundenen Zustimmungs-Digest des Bereitstellungsdatensatzes übereinstimmt:

- Ein veralteter Kandidaten (anderer Digest) schlägt fehl.
- Ein nicht gebundener Kandidaten (keine Zustimmung) schlägt für restriktive Richtlinien fehl.
- Die Provenienz wird im Speicher konstruiert und nach der Zulassungsprüfung verworfen; sie wird nie zwischengespeichert oder über Kandidaten hinweg wiederverwendet.

## 6. Design-Einfluss aus erhaltenem Branch

Der erhaltene Branch-Head [`28842990d8fe86cc9090b1867c6b503b57adccdc`](https://github.com/mcpdev80/baseharbor/commit/28842990d8fe86cc9090b1867c6b503b57adccdc) auf `lane/0427-186-target-policy-presets` demonstriert das Core-verifizierte Quell-Provenienz-Muster:

- `internal/deployment/immutable_provenance.go`: Core-eigene, nicht fälschbare `ImmutableProvenance` mit `FromVerifiedCandidate()`, `ConfirmApproved()` und Adaptern für private Felder.
- `cmd/baha/deployment_record.go`: `recordDeploymentBeforeMutation` baut Admission-Evidence aus dem eigümerverifizierten `DeploymentRecord.Source` statt aus nil.
- `cmd/baha/app_remote_lifecycle.go`: `executeRemoteApplicationApply` lädt den eigümerverifizierten Datensatz vorab und lässt ihn aus seiner verifizierten Quelle zu.

**Dieses Design behauptet nicht, dass das aufgeschobene Feature implementiert ist.** Der erhaltene Branch ist ein Design-Einfluss, keine abgeschlossene Implementierung. Das v0.4.29-Release wird die hier definierten Verträge implementieren, nachdem die Voraussetzung erfüllt ist.

## 7. Abnahmekriterien (nur Design)

- [x] Das Design benennt autoritative Quellen, Aktualitäts-/Current-Candidate-Bindung und Verifikationsverhalten für Ziel-Branch, Remote und Image-Digest-Fakten.
- [x] Das Design benennt die Beleg-/Bestätigungsgrenze des Quellmodells und Lese-/Schreib-Verschlüsselung und Zugriffsumfang für Voreinstellungen.
- [x] Der erhaltene Branch-Head ist als Design-Eingang verlinkt; die Aufgabe behauptet NICHT, das aufgeschobene Feature sei implementiert.
- [x] Die Karte bleibt geplant und wartet auf den v0.4.29 release-start intake prerequisite; `early=true` dokumentiert Owner-Absicht, dieses Design nach der Voraussetzung nach vorne zu ziehen.
- [x] Keine Code-, CI- oder UI-Abnahmekriterien.

## 8. Nicht im Geltungsbereich

- Implementierung oder Produktcode.
- CI-Workflow-Verdrahtung.
- UI.

## 9. Nächste Schritte

1. Auf den v0.4.29 release-start intake prerequisite warten ([t-20261017-release-0-4-29-updates](https://github.com/mcpdev80/baseharbor-plan/blob/main/tasks/t-20261017-release-0-4-29-updates.md)).
2. Nach Erfüllung der Voraussetzung die hier definierten Verträge in einer neuen Aufgabe implementieren.
3. Die Implementierung wird die Core-verifizierte Quell-Provenienz in den Apply-Pfad einverleiben und den aktuellen `EvaluateDeploymentAdmission(policy, nil)`-Vertrag ersetzen.
4. Die Implementierung wird die hier definierte Beleg-/Bestätigungsgrenze und Lese-/Schreib-Verschlüsselung und Zugriffsumfang bewahren.

## Referenzen

- [Erhaltener Branch-Head](https://github.com/mcpdev80/baseharbor/commit/28842990d8fe86cc9090b1867c6b503b57adccdc)
- [Aufgabenkarte](https://github.com/mcpdev80/baseharbor-plan/blob/main/tasks/t-20261122-r29-target-policy-source-ingress-attestation-design.md)
- [v0.4.29 Release](https://github.com/mcpdev80/baseharbor-plan/blob/main/releases/v0.4.29.md)
- [BaseHarbor-Entwicklungsrichtlinien](../DEVELOPMENT_GUIDELINES.md)
