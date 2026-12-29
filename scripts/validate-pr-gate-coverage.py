#!/usr/bin/env python3
"""Validate and resolve declarative PR source-to-gate coverage contracts."""
from __future__ import annotations

import argparse
import json
from pathlib import Path
import re
import sys

ROOT = Path(__file__).resolve().parent
SCHEMA = "baseharbor.pr-gate-coverage/v1"
NATIVE_MINIMA_SCHEMA = "baseharbor.pr-native-source-minima/v1"
NATIVE_MINIMA_FILENAME = "pr-native-source-minima.json"
# Optional explicit trusted-base signal requesting a native qualification
# group for every PR planned against the verified trusted base (card
# 0428-429). Absent signal: no group is requested and existing routing is
# unchanged. The signal is read only from the trusted catalog; candidate
# coverage can neither add nor remove nor alter it.
NATIVE_QUALIFICATION_GROUPS_KEY = "native_qualification_groups"
SURFACE_RE = re.compile(r"^[a-z][a-z0-9_.-]*$")
# Group identifiers use the same lowercase identifier shape as surfaces.
QUALIFICATION_GROUP_RE = SURFACE_RE
TEST_NAME_RE = re.compile(r"^Test[A-Za-z0-9_]+$")


def resolve_covered_gates(changed_paths: list[str], coverage: dict,
                          statuses: dict[str, str] | None = None) -> tuple[list[str], list[str]]:
    """Resolve changed repository paths to owning runtime gates.

    Paths inherit coverage from their declared package/component root. Any path
    without a declared owner is returned as unresolved for the caller's
    conservative fallback; it is never silently treated as covered.

    When a path->status map is given, a path whose change status is 'deleted'
    is resolved by its deletion alone: it neither demands a catalog owner nor
    selects gates (card 0428-253, precedent #1789, where the candidate-added
    advisory job aborted the candidate planner on a dead file whose catalog
    row had already been removed). Callers decide when a deletion counts as
    deliberate and pre-filter the map; every other status keeps the original
    fail-loud behavior.
    """
    statuses = statuses or {}
    packages = coverage.get("packages", [])
    components = coverage.get("components", [])
    gates = coverage.get("gates", [])
    unresolved: list[str] = []
    selected_gates: set[str] = set()
    for changed in changed_paths:
        owners = [row for row in components if isinstance(row, dict)
                  and row.get("path") == changed]
        if not owners:
            owners = [row for row in packages if isinstance(row, dict)
                      and isinstance(row.get("path"), str)
                      and (changed == row["path"] or changed.startswith(row["path"].rstrip("/") + "/"))]
        # A deleted path is resolved by its deletion alone: it never
        # contributes selected gates, whether or not a row still covers it.
        if statuses.get(changed) == "deleted":
            continue
        if not owners:
            unresolved.append(changed)
            continue
        longest = max(len(row["path"].rstrip("/")) for row in owners)
        source_surfaces = set().union(*(set(row.get("surfaces", [])) for row in owners
                                        if len(row["path"].rstrip("/")) == longest))
        matching = {row["id"] for row in gates if isinstance(row, dict)
                    and row.get("selection_scope", "focused") == "focused"
                    and source_surfaces.intersection(row.get("covers", []))
                    and isinstance(row.get("id"), str)}
        # Shared/runtime-neutral source changes run one representative runtime
        # gate (Docker). A Podman-specific source has no Docker sibling in its
        # own contract and therefore keeps its exact Podman gate. Resolve each
        # source independently so a separate Podman-only source in the same
        # change set is not erased by a shared Docker source.
        runtime_specific = any(
            row.get("runtime_specific") is True and
            len(row["path"].rstrip("/")) == longest
            for row in owners)
        for gate_id in list(matching):
            parts = gate_id.split("/")
            if not runtime_specific and len(parts) >= 3 and parts[1] == "podman":
                docker_sibling = "/".join((parts[0], "docker", *parts[2:]))
                if docker_sibling in matching:
                    matching.remove(gate_id)
        selected_gates.update(matching)
    selected_gates = sorted(selected_gates)
    return selected_gates, unresolved


# Trusted policy, evaluated independently of PR catalog content. Keep sources
# that already have exact or package ownership on their existing routes.
# Every family is an exact reviewed tuple of (pattern, bound IDs, expected
# gate IDs, expected native check IDs). The expected resolutions are policy
# constants: the inheritance verification compares the merged catalog against
# them, never against the catalog being inherited (card 0429-069).
_TRUSTED_NATIVE_FAMILIES = (
    (re.compile(r'internal/application/(?:postgres_backup|shared_postgres|shared_core_sql)'
                r'(?:_[a-z0-9_]+)?\.go'),
     ('native/docker/data-capabilities', 'native/podman/data-capabilities'),
     ('atomic/docker/data-capabilities', 'atomic/podman/data-capabilities'),
     ('native/docker/data-capabilities', 'native/podman/data-capabilities')),
    # The reviewed remote-workstation lifecycle is shared across Docker and
    # Podman. New platform splits of these specific production seams inherit
    # both existing onboarding gates; unrelated CLI and authority filenames
    # remain subject to exact trusted ownership and minima.
    (re.compile(r'(?:cmd/baha/remote_offboard|'
                r'internal/controlplaneruntime/workstation_(?:auth|only))'
                r'(?:_(?:linux|darwin|windows|unix))?\.go'),
     ('native/docker/onboarding', 'native/podman/workstation-onboarding'),
     (),
     ('native/docker/onboarding', 'native/podman/workstation-onboarding')),
    # The reviewed atomic credential-rotation seam is shared across Docker and
    # Podman. Only the exact credential_rotation.go file and its specifically
    # reviewed platform/semantic splits inherit both existing atomic
    # control-plane-recovery gates. No broad credential substring, no pki or
    # replication rotation, no arbitrary suffixes or test files.
    (re.compile(r'cmd/baha/runtime_credential_rotation'
                r'(?:_(?:linux|darwin|windows))?\.go'),
     ('atomic/docker/control-plane-recovery', 'atomic/podman/control-plane-recovery'),
     ('atomic/docker/control-plane-recovery', 'atomic/podman/control-plane-recovery'),
     ()),
    # The reviewed HTTP gateway service-access seam is shared across Docker and
    # Podman. Only the exact http_gateway.go file and its specifically reviewed
    # platform/semantic splits inherit all four reviewed pairs: the atomic
    # data-capabilities, observability and loki-runtime gates for both engines
    # plus both native data-capabilities checks. No arbitrary suffixes or
    # unrelated gateway files.
    (re.compile(r'internal/serviceaccess/http_gateway'
                r'(?:_(?:linux|darwin|windows))?\.go'),
     ('atomic/docker/data-capabilities', 'atomic/podman/data-capabilities',
      'atomic/docker/observability', 'atomic/podman/observability',
      'atomic/docker/loki-runtime', 'atomic/podman/loki-runtime',
      'native/docker/data-capabilities', 'native/podman/data-capabilities'),
     ('atomic/docker/data-capabilities', 'atomic/podman/data-capabilities',
      'atomic/docker/observability', 'atomic/podman/observability',
      'atomic/docker/loki-runtime', 'atomic/podman/loki-runtime'),
     ('native/docker/data-capabilities', 'native/podman/data-capabilities')),
    # Exact shared Compose project resource inventory controls lifecycle and
    # cleanup ownership on both engines. Inherit the existing lifecycle,
    # connectivity and data-capability routes for this production seam and
    # its specific resource-type/platform splits, not arbitrary runtime code.
    (re.compile(r"internal/runtime/compose_resources"
                r"(?:_(?:inventory|containers|networks|volumes))?"
                r"(?:_(?:linux|darwin|windows))?\.go"),
     ("atomic/docker/lifecycle", "atomic/podman/lifecycle",
      "atomic/docker/connectivity", "atomic/podman/connectivity",
      "atomic/docker/data-capabilities", "atomic/podman/data-capabilities",
      "native/docker/data-capabilities", "native/podman/data-capabilities"),
     ("atomic/docker/lifecycle", "atomic/podman/lifecycle",
      "atomic/docker/connectivity", "atomic/podman/connectivity",
      "atomic/docker/data-capabilities", "atomic/podman/data-capabilities"),
     ("native/docker/data-capabilities", "native/podman/data-capabilities")),
    # Valkey emission and ACL rotation require the dedicated durable/HA/UI
    # provider tests on both engines, in addition to generic lifecycle evidence.
    (re.compile(r'internal/application/valkey_(?:ha|credential_rotation(?:_helpers|_runtime)?)(?:_(?:linux|darwin|windows))?\.go'),
     ('atomic/docker/data-capabilities', 'atomic/podman/data-capabilities',
      'atomic/docker/lifecycle', 'atomic/podman/lifecycle',
      'atomic/docker/durable-key-value', 'atomic/podman/durable-key-value',
      'native/docker/data-capabilities', 'native/podman/data-capabilities'),
     ('atomic/docker/data-capabilities', 'atomic/podman/data-capabilities',
      'atomic/docker/lifecycle', 'atomic/podman/lifecycle',
      'atomic/docker/durable-key-value', 'atomic/podman/durable-key-value'),
     ('native/docker/data-capabilities', 'native/podman/data-capabilities')),
    # Shared backend TLS and provider PKI cross Valkey, RabbitMQ and MongoDB.
    # Keep their dedicated backend gates plus the existing PostgreSQL/data routes.
    (re.compile(r'internal/application/(?:backend_tls|provider_pki_rotation_runtime)(?:_(?:linux|darwin|windows))?\.go'),
     ('atomic/docker/data-capabilities', 'atomic/podman/data-capabilities',
      'atomic/docker/observability', 'atomic/podman/observability',
      'atomic/docker/policy', 'atomic/podman/policy',
      'atomic/docker/control-plane-recovery', 'atomic/podman/control-plane-recovery',
      'atomic/docker/durable-key-value', 'atomic/podman/durable-key-value',
      'atomic/docker/rabbitmq-runtime', 'atomic/podman/rabbitmq-runtime',
      'atomic/docker/mongodb-runtime', 'atomic/podman/mongodb-runtime',
      'native/docker/data-capabilities', 'native/podman/data-capabilities'),
     ('atomic/docker/data-capabilities', 'atomic/podman/data-capabilities',
      'atomic/docker/observability', 'atomic/podman/observability',
      'atomic/docker/policy', 'atomic/podman/policy',
      'atomic/docker/control-plane-recovery', 'atomic/podman/control-plane-recovery',
      'atomic/docker/durable-key-value', 'atomic/podman/durable-key-value',
      'atomic/docker/rabbitmq-runtime', 'atomic/podman/rabbitmq-runtime',
      'atomic/docker/mongodb-runtime', 'atomic/podman/mongodb-runtime'),
     ('native/docker/data-capabilities', 'native/podman/data-capabilities')),
    # The exact backend verification executor currently probes SQL and Valkey,
    # so require the dedicated persistent Valkey write/read gate in addition.
    (re.compile(r'internal/application/runtime_backend_probe(?:_(?:linux|darwin|windows))?\.go'),
     ('atomic/docker/data-capabilities', 'atomic/podman/data-capabilities',
      'atomic/docker/observability', 'atomic/podman/observability',
      'atomic/docker/policy', 'atomic/podman/policy',
      'atomic/docker/control-plane-recovery', 'atomic/podman/control-plane-recovery',
      'atomic/docker/durable-key-value', 'atomic/podman/durable-key-value',
      'native/docker/data-capabilities', 'native/podman/data-capabilities'),
     ('atomic/docker/data-capabilities', 'atomic/podman/data-capabilities',
      'atomic/docker/observability', 'atomic/podman/observability',
      'atomic/docker/policy', 'atomic/podman/policy',
      'atomic/docker/control-plane-recovery', 'atomic/podman/control-plane-recovery',
      'atomic/docker/durable-key-value', 'atomic/podman/durable-key-value'),
     ('native/docker/data-capabilities', 'native/podman/data-capabilities')),
    # Runtime resource reconciliation spans SQL, Valkey, RabbitMQ, MongoDB
    # and app ownership. Require the exact selective native cleanup tests too.
    (re.compile(r'internal/application/runtime_lifecycle(?:_(?:linux|darwin|windows))?\.go'),
     ('atomic/docker/data-capabilities', 'atomic/podman/data-capabilities',
      'atomic/docker/lifecycle', 'atomic/podman/lifecycle',
      'atomic/docker/connectivity', 'atomic/podman/connectivity',
      'atomic/docker/observability', 'atomic/podman/observability',
      'atomic/docker/policy', 'atomic/podman/policy',
      'atomic/docker/durable-key-value', 'atomic/podman/durable-key-value',
      'atomic/docker/rabbitmq-runtime', 'atomic/podman/rabbitmq-runtime',
      'atomic/docker/mongodb-runtime', 'atomic/podman/mongodb-runtime',
      'integration/docker/coreless-lifecycle', 'integration/podman/coreless-lifecycle',
      'native/docker/data-capabilities', 'native/podman/data-capabilities',
      'native/docker/coreless-lifecycle', 'native/podman/coreless-lifecycle'),
     ('atomic/docker/data-capabilities', 'atomic/podman/data-capabilities',
      'atomic/docker/lifecycle', 'atomic/podman/lifecycle',
      'atomic/docker/connectivity', 'atomic/podman/connectivity',
      'atomic/docker/observability', 'atomic/podman/observability',
      'atomic/docker/policy', 'atomic/podman/policy',
      'atomic/docker/durable-key-value', 'atomic/podman/durable-key-value',
      'atomic/docker/rabbitmq-runtime', 'atomic/podman/rabbitmq-runtime',
      'atomic/docker/mongodb-runtime', 'atomic/podman/mongodb-runtime',
      'integration/docker/coreless-lifecycle', 'integration/podman/coreless-lifecycle'),
     ('native/docker/data-capabilities', 'native/podman/data-capabilities',
      'native/docker/coreless-lifecycle', 'native/podman/coreless-lifecycle')),
    # OTLP realization/retirement must exercise native registered-consumer
    # handoff, not merely Tempo reception and generic observability.
    (re.compile(r'internal/telemetry/(?:otlp(?:_identity)?|realization|runtime_retirement)(?:_(?:linux|darwin|windows))?\.go'),
     ('atomic/docker/observability', 'atomic/podman/observability',
      'atomic/docker/tempo-runtime', 'atomic/podman/tempo-runtime',
      'integration/docker/coreless-lifecycle', 'integration/podman/coreless-lifecycle',
      'native/docker/coreless-lifecycle', 'native/podman/coreless-lifecycle'),
     ('atomic/docker/observability', 'atomic/podman/observability',
      'atomic/docker/tempo-runtime', 'atomic/podman/tempo-runtime',
      'integration/docker/coreless-lifecycle', 'integration/podman/coreless-lifecycle'),
     ('native/docker/coreless-lifecycle', 'native/podman/coreless-lifecycle')),
    # Application update and guarded doctor repair both cross repository
    # candidate consent, runtime reconciliation and durable recovery. Keep
    # their production lifecycle seams on both engines, including the native
    # coreless/data-capability checks. No generic app_* or arbitrary suffix.
    (re.compile(r'cmd/baha/(?:app_update|app_doctor_repair)'
                r'(?:_(?:linux|darwin|windows))?\.go'),
     ('atomic/docker/lifecycle', 'atomic/podman/lifecycle',
      'atomic/docker/backup-restore', 'atomic/podman/backup-restore',
      'atomic/docker/data-capabilities', 'atomic/podman/data-capabilities',
      'integration/docker/coreless-lifecycle', 'integration/podman/coreless-lifecycle',
      'native/docker/coreless-lifecycle', 'native/podman/coreless-lifecycle',
      'native/docker/data-capabilities', 'native/podman/data-capabilities'),
     ('atomic/docker/lifecycle', 'atomic/podman/lifecycle',
      'atomic/docker/backup-restore', 'atomic/podman/backup-restore',
      'atomic/docker/data-capabilities', 'atomic/podman/data-capabilities',
      'integration/docker/coreless-lifecycle', 'integration/podman/coreless-lifecycle'),
     ('native/docker/coreless-lifecycle', 'native/podman/coreless-lifecycle',
      'native/docker/data-capabilities', 'native/podman/data-capabilities')),
)

# Explicit, narrow Gate->Surface map (card 0429-069). Every family-bound gate
# or native check contributes exactly the protected source surface(s) it owns
# and no others. A blind source.gate.* prefix filter is deliberately NOT used:
# the atomic/*/loki-runtime gates carry only the shared gate.loki-runtime
# surface plus capability.* surfaces, so a prefix filter would silently inherit
# zero surfaces for them and drop the loki-runtime route.
_FAMILY_PROTECTED_SURFACES = {
    'atomic/docker/durable-key-value': ('gate.durable-key-value',),
    'atomic/podman/durable-key-value': ('gate.durable-key-value',),
    'atomic/docker/rabbitmq-runtime': ('gate.rabbitmq-runtime',),
    'atomic/podman/rabbitmq-runtime': ('gate.rabbitmq-runtime',),
    'atomic/docker/mongodb-runtime': ('gate.mongodb-runtime',),
    'atomic/podman/mongodb-runtime': ('gate.mongodb-runtime',),
    'atomic/docker/policy': ('source.gate.atomic.docker.policy',),
    'atomic/podman/policy': ('source.gate.atomic.podman.policy',),
    'atomic/docker/tempo-runtime': ('gate.tempo-runtime',),
    'atomic/podman/tempo-runtime': ('gate.tempo-runtime',),
    "atomic/docker/connectivity": ("source.gate.atomic.docker.connectivity",),
    "atomic/podman/connectivity": ("source.gate.atomic.podman.connectivity",),
    'atomic/docker/lifecycle': ('source.gate.atomic.docker.lifecycle',),
    'atomic/podman/lifecycle': ('source.gate.atomic.podman.lifecycle',),
    'atomic/docker/backup-restore': ('source.gate.atomic.docker.backup.restore',),
    'atomic/podman/backup-restore': ('source.gate.atomic.podman.backup.restore',),
    'integration/docker/coreless-lifecycle': ('source.gate.integration.docker.coreless.lifecycle',),
    'integration/podman/coreless-lifecycle': ('source.gate.integration.podman.coreless.lifecycle',),
    'native/docker/coreless-lifecycle': ('source.gate.integration.docker.coreless.lifecycle',),
    'native/podman/coreless-lifecycle': ('source.gate.integration.podman.coreless.lifecycle',),
    'atomic/docker/data-capabilities': ('source.gate.atomic.docker.data.capabilities',),
    'atomic/podman/data-capabilities': ('source.gate.atomic.podman.data.capabilities',),
    'atomic/docker/observability': ('source.gate.atomic.docker.observability',),
    'atomic/podman/observability': ('source.gate.atomic.podman.observability',),
    'atomic/docker/loki-runtime': ('gate.loki-runtime',),
    'atomic/podman/loki-runtime': ('gate.loki-runtime',),
    'atomic/docker/control-plane-recovery': ('source.gate.atomic.docker.control.plane.recovery',),
    'atomic/podman/control-plane-recovery': ('source.gate.atomic.podman.control.plane.recovery',),
    'native/docker/data-capabilities': ('source.gate.atomic.docker.data.capabilities',),
    'native/podman/data-capabilities': ('source.gate.atomic.podman.data.capabilities',),
    'native/docker/onboarding': ('workstation.onboarding',),
    'native/podman/workstation-onboarding': ('workstation.onboarding',),
}


def trusted_native_family(path: str) -> tuple[str, ...]:
    return next((ids for pattern, ids, _gates, _native in _TRUSTED_NATIVE_FAMILIES
                 if isinstance(path, str) and pattern.fullmatch(path)), ())


def _family_expected_resolution(ids: tuple[str, ...]) -> tuple[tuple[str, ...], tuple[str, ...]]:
    for _pattern, family_ids, expected_gates, expected_native in _TRUSTED_NATIVE_FAMILIES:
        if family_ids == tuple(ids):
            return expected_gates, expected_native
    raise ValueError('trusted native source family has no expected resolution: '
                     + ', '.join(ids))


def _require_family_definition(check: str, gate_rows: list, native_rows: list,
                               gate_counts: dict, native_counts: dict, path: str) -> None:
    """Fail closed on any missing, duplicated, mis-scoped or drifted family gate.

    Card 0429-069: every bound family ID must resolve to exactly one focused
    trusted definition whose runtime matches its ID and whose covers include
    the exact protected surface(s) of the family map. A missing, duplicated,
    release-only, wrong-runtime or covers-drifted definition fails closed
    instead of inheriting a partial or empty route.
    """
    if check not in _FAMILY_PROTECTED_SURFACES:
        raise ValueError('trusted native source family lacks its protected surface '
                         'map for ' + check + ' (family of ' + path + ')')
    in_gates = gate_counts.get(check, 0)
    in_native = native_counts.get(check, 0)
    if in_gates == 0 and in_native == 0:
        raise ValueError('trusted native source family is missing a required check: ' + path)
    if in_gates + in_native > 1:
        raise ValueError('trusted native source family found duplicate trusted '
                         'definitions for ' + check + ' (family of ' + path + ')')
    row = next((row for row in (gate_rows if in_gates else native_rows)
                if isinstance(row, dict) and row.get('id') == check), None)
    if row is None:
        raise ValueError('trusted native source family is missing a required check: ' + path)
    if row.get('selection_scope', 'focused') != 'focused':
        raise ValueError('trusted native source family requires focused scope for '
                         + check + ' (family of ' + path + ')')
    parts = check.split('/')
    expected_runtime = parts[1] if len(parts) >= 2 else None
    if expected_runtime not in {'docker', 'podman'} or row.get('runtime') != expected_runtime:
        raise ValueError('trusted native source family found a wrong runtime for '
                         + check + ' (family of ' + path + ')')
    covers = row.get('covers')
    if not isinstance(covers, list) or not covers:
        raise ValueError('trusted native source family found empty covers for '
                         + check + ' (family of ' + path + ')')
    for surface in _FAMILY_PROTECTED_SURFACES[check]:
        if surface not in covers:
            raise ValueError('trusted native source family found drifted covers for '
                             + check + ': missing ' + surface + ' (family of ' + path + ')')


def _verify_family_resolution(bindings: dict, merged: dict) -> None:
    """Verify every inherited source resolves to exactly its expected IDs.

    Card 0429-069: after the merge, resolve_covered_gates and
    resolve_native_checks must return precisely the family's expected gate and
    native check IDs for every inherited path. A divergent route (an extra
    catalog owner, a dropped engine sibling or a lost native link) fails closed
    instead of emitting a silently different matrix.
    """
    for path, ids in sorted(bindings.items()):
        expected_gates, expected_native = _family_expected_resolution(ids)
        gates, unresolved = resolve_covered_gates([path], merged)
        if unresolved or gates != sorted(expected_gates):
            raise ValueError('trusted native source family resolution mismatch for '
                             + path + ': expected gates '
                             + (', '.join(sorted(expected_gates)) or 'none')
                             + ' but resolved ' + (', '.join(gates) or 'none'))
        native = resolve_native_checks([path], merged)
        if native != sorted(expected_native):
            raise ValueError('trusted native source family native resolution mismatch '
                             'for ' + path + ': expected '
                             + (', '.join(sorted(expected_native)) or 'none')
                             + ' but resolved ' + (', '.join(native) or 'none'))


def inherit_native_source_families(paths: list[str], coverage: dict) -> tuple[dict, set[str]]:
    """Bind previously uncatalogued sources to both trusted engines by family."""
    _, unowned = resolve_covered_gates(paths, coverage)
    bindings = {}
    for path in sorted(set(unowned)):
        ids = trusted_native_family(path)
        if ids:
            bindings[path] = ids
    if not bindings:
        return coverage, set()
    gate_rows = coverage.get('gates', [])
    native_rows = coverage.get('native_checks', [])
    gate_counts: dict = {}
    for row in gate_rows:
        if isinstance(row, dict) and isinstance(row.get('id'), str):
            gate_counts[row['id']] = gate_counts.get(row['id'], 0) + 1
    native_counts: dict = {}
    for row in native_rows:
        if isinstance(row, dict) and isinstance(row.get('id'), str):
            native_counts[row['id']] = native_counts.get(row['id'], 0) + 1
    rows = list(coverage['components'])
    used_ids = {row['id'] for row in rows}
    links = {}
    for path, ids in bindings.items():
        for check in ids:
            _require_family_definition(check, gate_rows, native_rows,
                                       gate_counts, native_counts, path)
        component_id = 'source.inherited.' + path.removesuffix('.go').replace('/', '.')
        if component_id in used_ids:
            raise ValueError('trusted native source family component ID collides: ' + path)
        used_ids.add(component_id)
        # Explicit narrow Gate->Surface map: each family gate contributes
        # exactly its protected source surface(s), never a blind prefix of
        # unrelated catalog content (card 0429-069).
        surfaces = set()
        for check in ids:
            surfaces.update(_FAMILY_PROTECTED_SURFACES[check])
        rows.append({'id': component_id, 'path': path, 'runtime_specific': True,
                     'surfaces': sorted(surfaces)})
        for check in ids:
            links.setdefault(check, []).append(component_id)
    # Update native_checks matrix
    matrix = [{**row, 'source_components': row.get('source_components', []) + links[row['id']]}
              if row['id'] in links else row for row in coverage['native_checks']]
    merged = {**coverage, 'components': rows, 'native_checks': matrix}
    _verify_family_resolution(bindings, merged)
    return merged, set(bindings)


def candidate_source_missing(
    changed_paths: list[str],
    coverage: dict,
    tree: set[str] | str | None = None,
) -> list[str]:
    """Changed source rows whose declared file is absent from the candidate tree.

    A coverage row whose exact component path matches a changed path, or whose
    package root longest-prefix-absorbs that path, names a source the catalog
    claims to own. If that path is not present in the candidate tree, the row
    is a ghost: it still selects its declared gate by longest-prefix absorption,
    silently mapping an absent or typo'd file into a parent gate. This returns
    those paths so the caller can fail loud instead of absorbing a missing
    source, while a source present in the same candidate keeps selecting its
    declared gate.

    ``tree`` selects how presence is decided:

    * ``None`` — no filesystem given. A changed path the diff lists as changed is
      present by definition, so the guard only reports a declared source row
      whose changed path is *not* among the reported changed paths (a typo'd or
      renamed file still absorbed by a parent package).
    * an empty ``set`` — no filesystem and no changed paths, so every declared
      source is reported absent.
    * a path root string — the candidate checkout directory; a source is present
      when its declared path exists at that root.
    """
    if isinstance(tree, str):
        root = Path(tree)
        base = str(root) + "/"
        present = {
            str(rel)[len(base):].replace("\\", "/")
            for rel in root.rglob("*") if rel.is_file()
        }
    elif tree is None:
        present = {p for p in changed_paths if isinstance(p, str) and p}
    else:
        present = set(tree)
    packages = coverage.get("packages", [])
    components = coverage.get("components", [])
    missing: list[str] = []
    for changed in changed_paths:
        if not isinstance(changed, str) or not changed or changed in present:
            continue
        owners = [row for row in components
                  if isinstance(row, dict) and row.get("path") == changed]
        if not owners:
            owners = [row for row in packages if isinstance(row, dict)
                      and isinstance(row.get("path"), str)
                      and changed.startswith(row["path"].rstrip("/") + "/")]
        if owners:
            missing.append(changed)
    return missing


def unresolved_source_error(unowned: list[str]) -> str:
    """Build the fail-loud message for a changed source with no catalog entry.

    A changed source component that is not declared in the declarative
    coverage catalog must never resolve to an empty or gray matrix that
    passes the gate. This returns a precise, actionable error naming the
    missing catalog id (derived from the path) and the exact next step.
    """
    entries = []
    for path in unowned:
        component_id = "source." + path.replace("/", ".").replace(".", "_")
        entries.append(
            f"{path} (id {component_id}): add this source with its surfaces "
            f"to scripts/pr-gate-coverage.json, e.g. "
            f'{{"id": "{component_id}", "path": "{path}", '
            f'"surfaces": ["source.gate.atomic.docker.data.capabilities", '
            f'"source.gate.atomic.podman.data.capabilities"]}}'
        )
    return "uncataloged source change, no declared runtime gate owner: " + "; ".join(entries)


def runtime_unowned(paths: list[str]) -> list[str]:
    """Ordinary Go unit tests are package-discovered; native tests need routing."""
    return [path for path in paths if path.startswith(("cmd/", "internal/"))
            and (not path.endswith("_test.go")
                 or path.endswith(("_native_test.go", "_integration_test.go", "_acceptance_test.go")))]


def native_minimum_production_path(path: str) -> bool:
    """True for an ordinary non-test production source under cmd/ or internal/.

    These are the paths the additive candidate flow may register without a
    trusted catalog row. Review finding 0428-356 requires a trusted per-source
    native minimum for exactly this class; ordinary ``_test.go`` files stay
    package-discovered and native-suffixed tests keep their own routing.
    """
    return (isinstance(path, str) and path.startswith(("cmd/", "internal/"))
            and not path.endswith("_test.go"))


def native_minima_default_path() -> Path:
    """Locate the trusted native minima file for this validator instance.

    The primary location is beside this validator: the repository checkout in
    CLI mode and fixture trees in tests. Hosted CI extracts the trusted
    validator alone into a temporary directory; there the planner runs with the
    pinned trusted base checkout as working directory, so the same trusted
    file resolves from ``scripts/`` beneath the cwd. A candidate tree is never
    consulted; an unreadable or missing file fails closed at load time.
    """
    beside = ROOT / NATIVE_MINIMA_FILENAME
    if beside.is_file():
        return beside
    return Path.cwd() / "scripts" / NATIVE_MINIMA_FILENAME


def load_native_source_minima(path: str | Path | None = None) -> dict[str, list[str]]:
    """Load the trusted per-source minimum mapping of native surfaces.

    Owner-managed trusted data with exact production paths only — no glob or
    pattern invariants. Candidate declarations may satisfy a minimum but never
    shrink it. An empty ``surfaces`` list is an explicit Owner declaration that
    the source carries no native minimum. Any malformed entry fails closed.
    """
    source = Path(path) if path is not None else native_minima_default_path()
    try:
        data = json.loads(source.read_text())
    except (OSError, json.JSONDecodeError) as exc:
        raise ValueError(
            f"unreadable trusted native source minima {source}: {exc}") from exc
    if not isinstance(data, dict) or data.get("schema") != NATIVE_MINIMA_SCHEMA:
        raise ValueError(
            f"invalid trusted native source minima {source}: "
            f"schema must be {NATIVE_MINIMA_SCHEMA}")
    minima = data.get("minima")
    if not isinstance(minima, list):
        raise ValueError(
            f"invalid trusted native source minima {source}: minima must be an array")
    result: dict[str, list[str]] = {}
    for index, entry in enumerate(minima):
        if not isinstance(entry, dict):
            raise ValueError(f"native source minima[{index}] must be an object")
        entry_path = entry.get("path")
        surfaces = entry.get("surfaces")
        if (not isinstance(entry_path, str)
                or not native_minimum_production_path(entry_path)
                or any(ch in entry_path for ch in "*?[")
                or entry_path in result):
            raise ValueError(
                "native source minima[%d] must name a unique ordinary production "
                "path under cmd/ or internal/ (no _test.go, no patterns)" % index)
        if (not isinstance(surfaces, list)
                or any(not isinstance(surface, str) or not surface for surface in surfaces)
                or len(surfaces) != len(set(surfaces))):
            raise ValueError(
                f"native source minima[{index}].surfaces must be unique non-empty strings")
        result[entry_path] = list(surfaces)
    return result


def approved_candidate_minima(trusted: dict[str, list[str]], candidate: dict[str, list[str]],
                               changed_paths: list[str]) -> dict[str, list[str]]:
    """Allow only exact, non-empty minima for newly mapped changed sources."""
    if any(path not in candidate or set(candidate[path]) != set(surfaces)
           for path, surfaces in trusted.items()):
        raise ValueError("candidate cannot remove or change trusted native minima")
    additions = {path: surfaces for path, surfaces in candidate.items() if path not in trusted}
    if any(path not in changed_paths or not surfaces for path, surfaces in additions.items()):
        raise ValueError("candidate minimum must be non-empty and for a changed production source")
    return additions


def enforce_native_source_minimum(row: dict, merged: dict,
                                  minima: dict[str, list[str]], *,
                                  require_all_runtimes: bool = False) -> None:
    """Fail closed when a newly registered production source misses its minimum.

    A candidate may add a native binding but never remove a trusted minimum:
    the declared surfaces must include every required native surface, every
    required surface must be backed by a trusted native check, and the focused
    native checks covering the required surfaces must actually resolve for the
    new source after the merge.
    """
    path = row["path"]
    if not native_minimum_production_path(path):
        return
    if path not in minima:
        raise ValueError(
            "missing trusted native minimum mapping for new production source "
            + path + ": add an exact entry with its required native surfaces to "
            "scripts/pr-native-source-minima.json before registering the source")
    required = minima[path]
    declared = {surface for surface in row.get("surfaces", [])
                if isinstance(surface, str)}
    missing = sorted(set(required) - declared)
    if missing:
        raise ValueError(
            "candidate source surfaces shrink the trusted native minimum for "
            + path + ": missing " + ", ".join(missing))
    if not required:
        return
    covered = {surface for check in merged.get("native_checks", [])
               if isinstance(check, dict)
               for surface in check.get("covers", []) if isinstance(surface, str)}
    unbacked = sorted(set(required) - covered)
    if unbacked:
        raise ValueError(
            "trusted native minimum for " + path + " references surfaces no native "
            "check covers: " + ", ".join(unbacked))
    expected = {check["id"] for check in merged.get("native_checks", [])
                if isinstance(check, dict)
                and check.get("selection_scope", "focused") == "focused"
                and isinstance(check.get("id"), str)
                and set(check.get("covers", [])) & set(required)}
    # Mirror the resolve_native_checks representative rule: a shared component
    # uses Docker when both engine siblings cover the same minimum.
    if not require_all_runtimes and row.get("runtime_specific") is not True:
        for check_id in list(expected):
            parts = check_id.split("/")
            if len(parts) == 3 and parts[0] == "native" and parts[1] == "podman":
                if f"native/docker/{parts[2]}" in expected:
                    expected.discard(check_id)
    selected = set(resolve_native_checks([path], merged))
    omitted = sorted(expected - selected)
    if omitted:
        raise ValueError(
            "candidate source omits required native check binding for " + path
            + ": " + ", ".join(omitted))


def catalog_for_release_label_change(coverage: dict, candidate: dict | None,
                                     changed_paths: list[str]) -> dict | None:
    """Use the prior policy to check a Develop PR that only advances its label."""
    label_files = {'scripts/pr-gate-coverage.json', 'scripts/pr-gate-map-v1.json'}
    paths = set(changed_paths)
    if (not isinstance(candidate, dict) or not label_files <= paths
            or not paths <= label_files | {'scripts/release-requirements.json'}):
        return candidate
    version = r'v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)'
    current = re.fullmatch(version, str(coverage.get('release')))
    proposed = re.fullmatch(version, str(candidate.get('release')))
    if not current or not proposed or tuple(map(int, proposed.groups())) <= tuple(map(int, current.groups())):
        return candidate
    normalized = dict(candidate, release=coverage['release'])
    if normalized == coverage:
        return coverage
    return candidate


def additive_candidate_coverage(coverage: dict, candidate: dict,
                                unowned: list[str], requirements: dict,
                                changed_paths: list[str] | None = None,
                                native_minima: dict[str, list[str]] | None = None, *,
                                approved_native_additions: dict[str, list[str]] | None = None) -> dict:
    """Add exact changed source mappings and their native links; retain trusted policy."""
    if (not isinstance(candidate, dict) or candidate.get("schema") != coverage.get("schema")
            or candidate.get("release") != coverage.get("release")
            or not isinstance(candidate.get("components"), list)
            or not isinstance(candidate.get("native_checks"), list)):
        raise ValueError("invalid candidate coverage")
    wanted = set(unowned)
    changed = set(changed_paths or unowned) | wanted
    trusted_by_path = {row["path"]: row for row in coverage["components"]}
    incoming = {}
    for row in candidate["components"]:
        if not isinstance(row, dict) or row.get("path") not in changed:
            continue
        path = row["path"]
        if path in incoming:
            raise ValueError("duplicate candidate source path: " + path)
        incoming[path] = row
    if wanted - incoming.keys():
        raise ValueError(unresolved_source_error(sorted(wanted - incoming.keys())))
    added = [incoming[path] for path in sorted(incoming.keys() - trusted_by_path.keys())]
    components = []
    for trusted in coverage["components"]:
        row = dict(trusted)
        additions = incoming.get(row["path"], {}).get("surfaces", [])
        if not isinstance(additions, list) or any(not isinstance(x, str) for x in additions):
            raise ValueError("invalid candidate source surfaces")
        row["surfaces"] = list(dict.fromkeys(row["surfaces"] + additions))
        components.append(row)
    changed_ids = {row.get("id") for row in components + added if row["path"] in changed}
    candidate_native = {}
    for row in candidate["native_checks"]:
        if not isinstance(row, dict) or not isinstance(row.get("id"), str):
            raise ValueError("invalid candidate native check")
        if row["id"] in candidate_native:
            raise ValueError("duplicate candidate native check")
        candidate_native[row["id"]] = row
    native = []
    for trusted in coverage.get("native_checks", []):
        row = dict(trusted)
        claimed = candidate_native.get(row.get("id"), {}).get("source_components", [])
        if not isinstance(claimed, list) or any(not isinstance(item, str) for item in claimed):
            raise ValueError("invalid candidate native source components")
        row["source_components"] = list(dict.fromkeys(
            row.get("source_components", []) + [item for item in claimed if item in changed_ids]))
        native.append(row)
    merged = dict(coverage)
    merged["components"] = components + added
    merged["native_checks"] = native
    errors = validate(merged, requirements)
    if errors:
        raise ValueError("invalid additive candidate coverage: " + "; ".join(errors))
    for row in added:
        selected, missing = resolve_covered_gates([row["path"]], merged)
        if missing or (not selected and not resolve_native_checks([row["path"]], merged)):
            raise ValueError("candidate source has no trusted focused gate: " + row["path"])
    # Review finding 0428-356: newly registered production sources are compared
    # against the trusted per-source native minimum. Candidate data may satisfy
    # it but never shrink it; a missing or incomplete minimum fails closed.
    production_additions = [row for row in added
                            if native_minimum_production_path(row["path"])]
    approved_native_additions = approved_native_additions or {}
    if set(approved_native_additions) - {row["path"] for row in production_additions}:
        raise ValueError("approved minimum has no newly registered production mapping")
    if production_additions:
        if native_minima is None:
            native_minima = load_native_source_minima()
        if native_minima.keys() & approved_native_additions.keys():
            raise ValueError("candidate cannot overwrite trusted native minima")
        combined = {**native_minima, **approved_native_additions}
        for row in production_additions:
            enforce_native_source_minimum(row, merged, combined,
                                          require_all_runtimes=row["path"] in approved_native_additions)
    return merged


def resolve_native_checks(changed_paths: list[str], coverage: dict) -> list[str]:
    """Resolve source components to exact runtime-specific native checks."""
    components = {row.get("id"): row for row in coverage.get("components", [])
                  if isinstance(row, dict) and isinstance(row.get("id"), str)}
    changed_ids = {component_id for component_id, component in components.items()
                   if component.get("path") in changed_paths}
    selected: set[str] = set()
    checks = [row for row in coverage.get("native_checks", [])
              if isinstance(row, dict)
              and row.get("selection_scope", "focused") == "focused"
              and isinstance(row.get("id"), str)]
    # Resolve per changed component. A shared component uses Docker as its
    # representative when both runtime variants cover that same component;
    # a separate Podman-only component in the same PR still selects Podman.
    for component_id in changed_ids:
        component = components[component_id]
        matching = {check["id"] for check in checks
                    if component_id in check.get("source_components", [])}
        # Runtime-specific components must retain both engine siblings. Shared
        # components use Docker as the representative when both are declared.
        if component.get("runtime_specific") is not True:
            for check_id in list(matching):
                parts = check_id.split("/")
                if len(parts) == 3 and parts[0] == "native" and parts[1] == "podman":
                    if f"native/docker/{parts[2]}" in matching:
                        matching.remove(check_id)
        selected.update(matching)
    return sorted(selected)


def _native_qualification_group_problems(coverage: dict) -> list[str]:
    """Fail-closed validation of the explicit trusted native qualification signal.

    Every declared member must resolve to exactly one trusted native check
    definition whose runtime matches the declaration and whose scope remains
    PR-focusable. An absent, duplicate, malformed or runtime-mismatched member
    is a problem: the qualification group then fails closed instead of running
    partially. An absent signal itself is valid and requests nothing.
    """
    problems: list[str] = []
    if NATIVE_QUALIFICATION_GROUPS_KEY not in coverage:
        return problems
    groups = coverage[NATIVE_QUALIFICATION_GROUPS_KEY]
    if not isinstance(groups, list):
        return [f"{NATIVE_QUALIFICATION_GROUPS_KEY} must be an array"]
    definitions: dict[str, dict] = {}
    duplicated_definitions: set[str] = set()
    native_checks = coverage.get("native_checks", [])
    if not isinstance(native_checks, list):
        # Malformed definitions resolve to no member at all: every declared
        # member then fails as unknown instead of crashing the resolver.
        native_checks = []
    for row in native_checks:
        if not isinstance(row, dict) or not isinstance(row.get("id"), str):
            continue
        if row["id"] in definitions:
            duplicated_definitions.add(row["id"])
        definitions[row["id"]] = row
    seen_groups: set[str] = set()
    for index, group in enumerate(groups):
        if not isinstance(group, dict):
            problems.append(f"native qualification group [{index}] must be an object")
            continue
        group_id = group.get("id")
        if (not isinstance(group_id, str)
                or not QUALIFICATION_GROUP_RE.fullmatch(group_id)):
            problems.append(
                f"native qualification group [{index}] has invalid id {group_id!r}")
        elif group_id in seen_groups:
            problems.append(f"duplicate native qualification group: {group_id}")
        else:
            seen_groups.add(group_id)
        members = group.get("members")
        if not isinstance(members, list) or not members:
            problems.append(
                f"native qualification group {group_id!r} members must be a non-empty array")
            continue
        seen_members: set[str] = set()
        for member_index, member in enumerate(members):
            if not isinstance(member, dict):
                problems.append(
                    f"native qualification group {group_id!r} member [{member_index}] "
                    "must be an object")
                continue
            member_id = member.get("id")
            runtime = member.get("runtime")
            if not isinstance(member_id, str) or not member_id:
                problems.append(
                    f"native qualification group {group_id!r} member [{member_index}] "
                    f"has invalid id {member_id!r}")
                continue
            if member_id in seen_members:
                problems.append(
                    f"duplicate native qualification member in group {group_id!r}: "
                    f"{member_id}")
                continue
            seen_members.add(member_id)
            definition = definitions.get(member_id)
            if definition is None:
                problems.append(
                    f"native qualification group {group_id!r} requires unknown "
                    f"native check {member_id!r}")
                continue
            if member_id in duplicated_definitions:
                problems.append(
                    f"native qualification member {member_id!r} has duplicate "
                    "trusted native definitions")
                continue
            if runtime not in {"docker", "podman"} or definition.get("runtime") != runtime:
                problems.append(
                    f"native qualification member {member_id!r} runtime {runtime!r} "
                    "does not match its trusted definition")
            if definition.get("selection_scope") == "release-only":
                problems.append(
                    f"native qualification member {member_id!r} is release-only "
                    "and cannot be required for PR qualification")
    return problems


def resolve_native_qualification_groups(coverage: dict) -> list[dict]:
    """Return the exact members of every group the trusted signal requests.

    The optional signal is verified trusted-base policy: an absent signal
    requests nothing and leaves existing changed-path and trusted-plan
    selection unchanged. A present signal must be complete and consistent;
    every declared member exists exactly once among the trusted native
    definitions with the declared runtime and a PR-focusable scope. Any
    absent, duplicate, malformed or runtime-mismatched member fails closed;
    there is no partial qualification group.
    """
    problems = _native_qualification_group_problems(coverage)
    if problems:
        raise ValueError(
            "invalid trusted native qualification signal: " + "; ".join(problems))
    members: list[dict] = []
    for group in coverage.get(NATIVE_QUALIFICATION_GROUPS_KEY, []):
        for member in group["members"]:
            members.append({"id": member["id"], "runtime": member["runtime"]})
    return members


def validate(coverage: dict, requirements: dict) -> list[str]:
    errors: list[str] = []
    if coverage.get("schema") != SCHEMA:
        errors.append(f"coverage schema must be {SCHEMA}")
    release = coverage.get("release")
    if not isinstance(release, str) or release not in requirements.get("releases", []):
        errors.append(f"coverage release {release!r} is not in release requirements")
    # Releases up to and including this PR's release field, in declared order. A gate whose
    # required_for lists only a release NEWER than this field is future coverage (see the
    # extra-rule note near line 252).
    _releases = requirements.get("releases", [])
    _prefix_idx = _releases.index(release) if release in _releases else len(_releases)
    releases_prefix = _releases[: _prefix_idx + 1]

    catalog_ids = {
        row.get("id") for row in requirements.get("gates", []) if isinstance(row, dict)
    }
    surfaces = coverage.get("surfaces")
    packages = coverage.get("packages", [])
    components = coverage.get("components")
    gates = coverage.get("gates")
    native_checks = coverage.get("native_checks")
    if (not isinstance(surfaces, list) or not isinstance(packages, list)
            or not isinstance(components, list) or not isinstance(gates, list)
            or not isinstance(native_checks, list)):
        return errors + ["coverage surfaces, packages, components, gates, and native_checks must be arrays"]

    declared_surfaces: set[str] = set()
    for index, surface in enumerate(surfaces):
        if not isinstance(surface, str) or not SURFACE_RE.fullmatch(surface):
            errors.append(f"surfaces[{index}] has invalid identifier {surface!r}")
        elif surface in declared_surfaces:
            errors.append(f"duplicate surface: {surface}")
        else:
            declared_surfaces.add(surface)

    package_paths: set[str] = set()
    package_surfaces: set[str] = set()
    for index, package in enumerate(packages):
        if not isinstance(package, dict):
            errors.append(f"packages[{index}] must be an object")
            continue
        path = package.get("path")
        if (not isinstance(path, str) or not path or path.startswith("/")
                or "\\" in path or ".." in Path(path).parts
                or path.rstrip("/") != path):
            errors.append(f"packages[{index}].path must be a normalized repository-relative directory")
        elif path in package_paths:
            errors.append(f"duplicate package coverage: {path}")
        else:
            package_paths.add(path)
        owners = package.get("surfaces")
        if not isinstance(owners, list) or not owners:
            errors.append(f"packages[{index}].surfaces must be a non-empty array")
            continue
        for surface in owners:
            if surface not in declared_surfaces:
                errors.append(f"package {path!r} references undeclared surface {surface!r}")
            else:
                package_surfaces.add(surface)

    component_ids: set[str] = set()
    component_paths: set[str] = set()
    component_surfaces: set[str] = set()
    for index, component in enumerate(components):
        if not isinstance(component, dict):
            errors.append(f"components[{index}] must be an object")
            continue
        component_id, path = component.get("id"), component.get("path")
        if not isinstance(component_id, str) or not SURFACE_RE.fullmatch(component_id):
            errors.append(f"components[{index}].id is invalid")
        elif component_id in component_ids:
            errors.append(f"duplicate source component: {component_id}")
        else:
            component_ids.add(component_id)
        if (not isinstance(path, str) or not path or path.startswith("/")
                or "\\" in path or ".." in Path(path).parts):
            errors.append(f"components[{index}].path must be a normalized repository-relative file path")
        elif path in component_paths:
            errors.append(f"duplicate component path: {path}")
        else:
            component_paths.add(path)
        owners = component.get("surfaces")
        if not isinstance(owners, list) or not owners:
            errors.append(f"components[{index}].surfaces must be a non-empty array")
            continue
        for surface in owners:
            if surface not in declared_surfaces:
                errors.append(f"component {component_id!r} references undeclared surface {surface!r}")
            else:
                component_surfaces.add(surface)
        if "runtime_specific" in component and type(component["runtime_specific"]) is not bool:
            errors.append(f"component {component_id!r} runtime_specific must be boolean")
        if "required_test_names" in component:
            names = component["required_test_names"]
            if (not isinstance(names, list) or not names or
                    any(not isinstance(name, str) or not TEST_NAME_RE.fullmatch(name)
                        for name in names) or len(names) != len(set(names))):
                errors.append(f"component {component_id!r} required_test_names must be unique Go test names")

    seen_gates: set[str] = set()
    gate_surfaces: set[str] = set()
    for index, gate in enumerate(gates):
        if not isinstance(gate, dict):
            errors.append(f"gates[{index}] must be an object")
            continue
        gate_id = gate.get("id")
        if not isinstance(gate_id, str) or gate_id not in catalog_ids:
            errors.append(f"gates[{index}] references unknown release gate {gate_id!r}")
            continue
        if gate_id in seen_gates:
            errors.append(f"duplicate gate coverage: {gate_id}")
        seen_gates.add(gate_id)
        parts = gate_id.split("/")
        if gate.get("selection_scope") not in {"focused", "release-only"}:
            errors.append(f"gate {gate_id} has invalid selection_scope")
        if len(parts) >= 3 and parts[0] in {"atomic", "ha", "integration", "journey"}:
            if gate.get("runtime") != parts[1]:
                errors.append(f"gate {gate_id} runtime does not match its ID")
        if parts[0] == "journey" and gate.get("selection_scope") != "release-only":
            errors.append(f"journey gate {gate_id} must be release-only for PR selection")
        covers = gate.get("covers")
        if not isinstance(covers, list) or not covers:
            errors.append(f"gates[{index}].covers must be a non-empty array")
            continue
        for surface in covers:
            if surface not in declared_surfaces:
                errors.append(f"gate {gate_id} covers undeclared surface {surface!r}")
            else:
                gate_surfaces.add(surface)

    for surface in sorted(package_surfaces - gate_surfaces):
        errors.append(f"source surface {surface!r} has no release gate owner")

    native_surfaces = {surface for check in native_checks if isinstance(check, dict)
                       for surface in check.get("covers", []) if isinstance(surface, str)}
    for surface in sorted(component_surfaces - gate_surfaces - native_surfaces):
        errors.append(f"source component surface {surface!r} has no release gate owner")
    required_ids = {row.get("id") for row in requirements.get("gates", [])
                    if isinstance(row, dict) and release in row.get("required_for", [])}
    missing = sorted(required_ids - seen_gates)
    # Future coverage (Owner authorization 2026-11-23, card 0428-208/#1746): a catalog
    # gate whose required_for lists only releases NEWER than this PR's release field
    # (e.g. required_for=["v0.4.28"] while release="v0.4.27") is intentional forward
    # planning and is allowed. It is excluded from `extra` so it does not fail as
    # "outside active release catalog". Gates required for the current release (the
    # active set above) remain mandatory via `missing` unchanged below.
    future_only_ids = {row.get("id") for row in requirements.get("gates", [])
                       if isinstance(row, dict)
                       and not (set(row.get("required_for", [])) <= set(releases_prefix))
                       and release not in row.get("required_for", [])}
    future_seen = {g for g in seen_gates if g in future_only_ids}
    extra = sorted((seen_gates - required_ids) - future_seen)
    if missing:
        errors.append("coverage catalog omits active release gates: " + ", ".join(missing))
    if extra:
        errors.append("coverage catalog includes gates outside active release catalog: " + ", ".join(extra))

    seen_native: set[str] = set()
    for index, check in enumerate(native_checks):
        if not isinstance(check, dict):
            errors.append(f"native_checks[{index}] must be an object")
            continue
        check_id = check.get("id")
        runtime = check.get("runtime")
        if not isinstance(check_id, str) or not check_id.startswith(f"native/{runtime}/"):
            errors.append(f"native_checks[{index}] ID must include its runtime")
        if runtime not in {"docker", "podman"}:
            errors.append(f"native_checks[{index}] has unsupported runtime {runtime!r}")
        if check_id in seen_native:
            errors.append(f"duplicate native check: {check_id}")
        seen_native.add(check_id)
        if check.get("selection_scope") not in {"focused", "release-only"}:
            errors.append(f"native check {check_id} has invalid selection_scope")
        covers = check.get("covers")
        if not isinstance(covers, list) or not covers:
            errors.append(f"native check {check_id} covers must be non-empty")
        elif any(surface not in declared_surfaces for surface in covers):
            errors.append(f"native check {check_id} covers an undeclared surface")
        owners = check.get("source_components")
        if not isinstance(owners, list) or not owners:
            errors.append(f"native check {check_id} source_components must be non-empty")
        elif any(owner not in component_ids for owner in owners):
            errors.append(f"native check {check_id} references an unknown source component")
    errors.extend(_native_qualification_group_problems(coverage))
    return errors


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--coverage", type=Path, default=ROOT / "pr-gate-coverage.json")
    parser.add_argument("--requirements", type=Path, default=ROOT / "release-requirements.json")
    args = parser.parse_args()
    try:
        coverage = json.loads(args.coverage.read_text())
        requirements = json.loads(args.requirements.read_text())
    except (OSError, json.JSONDecodeError) as exc:
        print(f"invalid coverage catalog input: {exc}", file=sys.stderr)
        return 2
    errors = validate(coverage, requirements)
    if errors:
        print("\n".join(errors), file=sys.stderr)
        return 1
    print("PR gate coverage catalog is valid")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
