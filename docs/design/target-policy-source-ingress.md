# Target Policy Source/Artifact Design (0429-016)

**Status:** Design-only. No implementation. Card remains planned, waiting for v0.4.29 release-start intake.  
**Release:** v0.4.29  
**Depends on:** [t-20261017-release-0-4-29-updates](https://github.com/mcpdev80/baseharbor-plan/blob/main/tasks/t-20261017-release-0-4-29-updates.md)  
**Design influence:** Preserved branch head [`28842990d8fe86cc9090b1867c6b503b57adccdc`](https://github.com/mcpdev80/baseharbor/commit/28842990d8fe86cc9090b1867c6b503b57adccdc) on `lane/0427-186-target-policy-presets`.  
**Early flag:** `early=true` records Owner intent to pull this design forward after the prerequisite.

## 1. Goal

Define the source-ingress and artifact-confirmation contracts needed before editable Target policy presets can be safely implemented. The apply path must pass **proven facts** to policy evaluation; `EvaluateDeploymentAdmission(policy, nil)` is **not** an acceptable contract.

## 2. Authoritative Sources for Policy Facts

### 2.1 Current-Candidate Binding

The apply path binds to a **current candidate** identified by:

- **Application identity** (`applicationID`): the resolved manifest's canonical application ID.
- **Deployment identity** (`DeploymentIdentity`): the owner-verified target deployment identity (application + target + deployment ID).
- **Candidate consent digest** (`CandidateConsent.Digest`): the canonical content hash of the validated candidate submission, binding the exact candidate contents.

A policy evaluation is only valid for the **exact candidate** whose consent digest matches the deployment record's bound consent. A stale or unbound candidate fails closed.

### 2.2 Target Branch

**Authoritative source:** Core-owned repository checkout at the applying choke point.

- The Core verifies the pinned Git candidate's checkout branch from the verified commit.
- The branch is **never** a workstation-provided claim.
- The branch identity is recorded in the immutable provenance as `Branch` and is only trusted when `SourceVerified=true`.
- **Freshness:** The branch reflects the exact commit the Core materialized; it is immutable for that candidate.

**Verification behavior:**
- `CommitVerified=true` only when the Core verified the staged candidate commits to a source commit.
- `Dirty=false` only when the verified Core materialization reports a clean tree (pinned Git candidate).
- The evaluator checks `policy.AllowsBranch(proof.branch)` against the verified branch, never a client-supplied claim.

### 2.3 Remote

**Authoritative source:** Core-owned repository checkout's origin, verified against the declared remote before binding.

- `RemoteCommitVerified=true` only when the Core verified the staged candidate's commit belongs to the declared remote.
- The Core checkout's origin is authenticated against the Target's configured remote URL before the candidate is bound.
- **Freshness:** The remote verification is bound to the exact candidate digest; a different commit or remote fails closed.

**Verification behavior:**
- The evaluator checks `proof.remoteCommitVerified` when `policy.RequireRemoteCommit=true`.
- An unverified remote yields `ImmutableProvenance{}` and the evaluator fails closed for restrictive policies.

### 2.4 Image Digest

**Authoritative source:** Core-verified OCI image digest of the delivered artifact.

- `ImageDigestVerified=true` only when the Core verified the OCI image digest.
- For OCI sources, the Core materializes the image and computes its digest.
- For repository sources, the image digest is verified during the delivery/materialization step.
- **Freshness:** The digest is bound to the exact candidate; a different artifact yields a different digest and fails closed.

**Verification behavior:**
- The evaluator checks `proof.imageDigestVerified` when `policy.RequireImageDigest=true`.
- An unverified or missing digest yields `ImmutableProvenance{}` and the evaluator fails closed.

### 2.5 Approval

**Authoritative source:** Core-verified operator authorization.

- `ApprovalVerified=true` only when the Core verified the operator authorization the Target policy requires.
- The approval is bound to the exact candidate consent digest.
- **Freshness:** The approval is time-bound to the candidate; a stale approval fails closed.

**Verification behavior:**
- The evaluator checks `proof.approvalVerified` when `policy.RequireApproval=true`.
- `ConfirmApproved()` is called only after the Core verifies the approval; it is never assembled from a client payload.

## 3. Evidence and Confirmation Boundary

### 3.1 ImmutableProvenance (Source Model)

The `ImmutableProvenance` struct is the Core-owned, unforgeable view of the source the deployment policy is evaluated against. Its fields are **private** to the deployment package and must never be assembled from a workstation, API or MCP payload.

**Fields:**
- `SourceVerified`: true only when the Core materialized and authenticated the exact candidate bytes.
- `Branch`: the verified checkout branch of the staged candidate (empty until verified).
- `Dirty`: true only when the verified Core materialization reports uncommitted content.
- `CommitVerified`: true only when the Core verified the staged candidate commits to a source commit.
- `RemoteCommitVerified`: true only when the Core verified the staged candidate's commit belongs to the declared remote.
- `ImageDigestVerified`: true only when the Core verified the OCI image digest.
- `ApprovalVerified`: true only when the Core verified the operator authorization.

**Boundary rules:**
1. **Never trust client metadata:** The provenance is built only from Core-owned source facts at the applying choke point.
2. **Fail closed:** An unbound identity, an absent verified digest, or an unknown source kind yields a nil `*ImmutableProvenance`, and the evaluator fails closed for any restrictive policy.
3. **One-way construction:** The provenance is constructed via `FromVerifiedCandidate()` or `AdmissionEvidenceForRemoteApply()`, which accept only Core-verified source facts. There is no public setter for the private fields.
4. **Single entry point:** Product admission paths use `AdmissionEvidenceForApplyingMutation()` or `AdmissionEvidenceForRemoteApply()` as the single provenance source.

### 3.2 DeploymentAdmissionEvidence (Policy Evaluator Input)

The `DeploymentAdmissionEvidence` struct is the private-field adapter the policy evaluator consumes. Its fields are private deliberately: a CLI/API/MCP JSON payload must never manufacture this proof.

**Mapping from ImmutableProvenance:**
- `sourceVerified` ← `ImmutableProvenance.SourceVerified`
- `branch` ← `ImmutableProvenance.Branch`
- `dirty` ← `ImmutableProvenance.Dirty`
- `commitVerified` ← `ImmutableProvenance.CommitVerified`
- `remoteCommitVerified` ← `ImmutableProvenance.RemoteCommitVerified`
- `imageDigestVerified` ← `ImmutableProvenance.ImageDigestVerified`
- `approvalVerified` ← `ImmutableProvenance.ApprovalVerified`

**Boundary:** A source-unverified provenance yields a nil evidence pointer, so the evaluator keeps failing closed.

### 3.3 DeploymentRecord.Source (Persisted Source Facts)

The `DeploymentRecord.Source` field persists the Core-computed source facts for the applied candidate:

- `Kind`: "repository" or "oci".
- `Repository`: the Core-owned repository root path (for repository sources).
- `Manifest`: the manifest path (for repository sources).
- `Revision`: the Core-computed content hash of the verified source (the candidate digest).
- `Digest`: the candidate digest (same as `Revision` for repository sources).

**Write boundary:**
- The record is written only after the Core verifies the source and binds it to the deployment identity.
- The `Digest` is the Core-computed content hash, never a client-supplied value.
- The record is owner-verified: only the Target's Core installation owner may write it.

**Read boundary:**
- The remote apply path loads the owner-verified deployment record up front and admits from its verified source.
- A missing record (a fresh apply that has not yet bound a pending record) yields nil evidence and a restrictive Target fails closed.
- The record's `Consent` field binds the exact candidate submission; a stale or mismatched consent fails closed.

### 3.4 CandidateConsent (Operator Confirmation)

The `CandidateConsent` struct binds the operator/automation consent to the exact validated candidate submission:

- `By`: the operator identity.
- `At`: the consent timestamp.
- `Digest`: the canonical content-hash of the candidate submission.

**Boundary:**
- The consent is verified by the Core before the candidate is applied.
- The consent digest pins the exact submission contents; any change to the candidate invalidates the consent.
- The consent is additive and nil on records written before this field existed; restored or observed-only records are never re-validated against it.

## 4. Read/Write Encryption and Access Scope for Presets

### 4.1 Policy Preset Read Scope

Policy presets (development, test, staging, production, custom) are **editable starting values** owned by the Target. They are read at the applying choke point to determine which restrictions apply.

**Access scope:**
- Presets are persisted in the Target's configuration and are readable only by the Target's Core installation owner.
- A preset is informational: only the persisted values, never a Target name, determine restrictions.
- Presets are validated for syntax only; branch and provenance checks must run within the Core-owned, authorized candidate admission path.

**Encryption:**
- Policy presets are stored in the Target's state directory, which is protected by the installation owner's access scope.
- The state directory is encrypted at rest when the Target's storage backend supports it (e.g., encrypted filesystem, encrypted volume).
- The Core does not transmit policy presets over the network; they are evaluated locally at the applying choke point.

### 4.2 Policy Preset Write Scope

Policy presets are written through the Target's configuration management path:

- **Owner-only write:** Only the Target's Core installation owner may write or modify a policy preset.
- **Audit trail:** Policy preset changes are recorded in the Target's audit log with the operator identity and timestamp.
- **Validation:** Presets are validated for syntax before persistence; invalid presets are rejected.

**No write from apply path:** The apply path **never** writes or modifies a policy preset. It only reads the persisted policy to evaluate admission.

### 4.3 ImmutableProvenance Write Scope

The `ImmutableProvenance` and `DeploymentAdmissionEvidence` are **never persisted**. They are constructed in-memory at the applying choke point and discarded after the admission check.

**Write boundary:**
- The provenance is constructed only from Core-owned source facts.
- There is no public API to write or modify the provenance; it is built via `FromVerifiedCandidate()` or the admission evidence adapters.
- The provenance is never transmitted over the network; it is evaluated locally.

### 4.4 DeploymentRecord Write Scope

The `DeploymentRecord` is persisted in the Target's state directory and is bound to the deployment identity.

**Write boundary:**
- The record is written only after the Core verifies the source and binds it to the deployment identity.
- The record is owner-verified: only the Target's Core installation owner may write it.
- The record's `Consent` field is written only after the Core verifies the operator consent.

**Read boundary:**
- The record is readable only by the Target's Core installation owner.
- The remote apply path loads the record up front and admits from its verified source.
- A record with a stale or mismatched consent fails closed.

## 5. Verification Behavior at the Apply Path

### 5.1 Local Apply Path

The local apply path (e.g., `baha app apply`) verifies the source at the applying choke point:

1. **Resolve candidate:** The Core resolves the candidate from the repository or OCI source.
2. **Verify source:** The Core materializes and authenticates the exact candidate bytes.
3. **Build provenance:** The Core builds `ImmutableProvenance` from the verified source facts.
4. **Evaluate admission:** The Core evaluates the Target's policy against the provenance via `EvaluateDeploymentAdmission(policy, evidence)`.
5. **Fail closed:** If the policy requires proof and the provenance is nil or unverified, the apply fails closed.

**Key point:** The local apply path **never** accepts a client-supplied proof. The provenance is built only from Core-owned source facts.

### 5.2 Remote Apply Path

The remote apply path (e.g., `baha app remote apply`) loads the owner-verified deployment record up front:

1. **Load record:** The Core loads the owner-verified `DeploymentRecord` for the resolved deployment identity.
2. **Build evidence:** The Core builds admission evidence from the record's verified source via `AdmissionEvidenceForRemoteApply()`.
3. **Evaluate admission:** The Core evaluates the Target's policy against the evidence via `EvaluateDeploymentAdmission(policy, evidence)`.
4. **Fail closed:** If the record is missing, unbound, or the source is unverifiable, the apply fails closed.

**Key point:** The remote apply path **never** trusts client metadata. The evidence is built only from the owner-verified record's Core-owned source facts.

### 5.3 Freshness and Current-Candidate Binding

The provenance is bound to the **exact candidate** whose consent digest matches the deployment record's bound consent:

- A stale candidate (different digest) fails closed.
- An unbound candidate (no consent) fails closed for restrictive policies.
- The provenance is constructed in-memory and discarded after the admission check; it is never cached or reused across candidates.

## 6. Design Influence from Preserved Branch

The preserved branch head [`28842990d8fe86cc9090b1867c6b503b57adccdc`](https://github.com/mcpdev80/baseharbor/commit/28842990d8fe86cc9090b1867c6b503b57adccdc) on `lane/0427-186-target-policy-presets` demonstrates the Core-verified source provenance pattern:

- `internal/deployment/immutable_provenance.go`: Core-owned, unforgeable `ImmutableProvenance` with `FromVerifiedCandidate()`, `ConfirmApproved()`, and private-field admission adapters.
- `cmd/baha/deployment_record.go`: `recordDeploymentBeforeMutation` builds admission evidence from the owner-verified `DeploymentRecord.Source` instead of nil.
- `cmd/baha/app_remote_lifecycle.go`: `executeRemoteApplicationApply` loads the owner-verified record up front and admits from its verified source.

**This design does not claim the deferred feature is implemented.** The preserved branch is a design influence, not a completed implementation. The v0.4.29 release will implement the contracts defined here after the prerequisite is met.

## 7. Acceptance Criteria (Design-Only)

- [x] The design specifies authoritative sources, freshness/current-candidate binding, and verification behavior for target branch, remote and image digest facts.
- [x] The design states the source model's evidence/confirmation boundary and read/write encryption and access scope for presets.
- [x] The preserved branch head is linked as design input; the task does not claim the deferred feature is implemented.
- [x] The card remains planned and waits for the v0.4.29 release-start intake prerequisite; `early=true` records Owner intent to pull this design forward after that prerequisite.
- [x] No code, CI or UI acceptance criteria.

## 8. Out of Scope

- Implementation or product code.
- CI workflow wiring.
- UI.

## 9. Next Steps

1. Wait for the v0.4.29 release-start intake prerequisite ([t-20261017-release-0-4-29-updates](https://github.com/mcpdev80/baseharbor-plan/blob/main/tasks/t-20261017-release-0-4-29-updates.md)).
2. After the prerequisite is met, implement the contracts defined here in a new task.
3. The implementation will wire the Core-verified source provenance into the apply path, replacing the current `EvaluateDeploymentAdmission(policy, nil)` contract.
4. The implementation will preserve the evidence/confirmation boundary and read/write encryption and access scope defined here.

## References

- [Preserved branch head](https://github.com/mcpdev80/baseharbor/commit/28842990d8fe86cc9090b1867c6b503b57adccdc)
- [Task card](https://github.com/mcpdev80/baseharbor-plan/blob/main/tasks/t-20261122-r29-target-policy-source-ingress-attestation-design.md)
- [v0.4.29 release](https://github.com/mcpdev80/baseharbor-plan/blob/main/releases/v0.4.29.md)
- [BaseHarbor development guidelines](../DEVELOPMENT_GUIDELINES.md)