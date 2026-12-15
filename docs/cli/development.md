# Development commands

Development commands configure how applications are created and worked on locally. Development preferences remain separate from portable Application Intent.

## Stack Profiles

```text
baha platform stack list
baha platform stack show NAME
baha platform stack new
```

Stack Profiles describe reusable development preferences and can be supplied by built-in, user, repository or organization catalogs.

## Developer access

```text
baha system credentials
baha system domain
```

These commands expose Target-local developer access information without changing application capability intent.

## Workspaces

Application workspace commands manage local source mappings for multi-repository applications. Sources are Git repositories, local directories or OCI images; components are optional unique identities, and several components may share one source.

Workspace paths are developer-local state and never become portable application identity.

The normal workspace surface is:

```text
baha app source status
baha app source update --check
baha app source update
```

`status` is read-only. `update --check` fetches upstream state and previews safe changes without moving checked-out revisions. `update` uses native Git and only performs fast-forward-only updates of clean branches with a configured upstream.

BaseHarbor never automatically stashes, resets, rebases, merges divergent history, resolves conflicts or switches branches. Dirty, detached, ahead-only and diverged repositories are left untouched with an actionable native-Git next step.

The existing `init`, `map`, `show` and `resolve` commands remain available for deterministic workspace mapping and resolution.

Application sources are Git repositories, local directories or OCI images. Components are optional unique identities; several components may share one source, and an initialized model may hold zero components until one is added. Maintain them incrementally:

```bash
baha app source init --local legacy=/srv/legacy-app --component api=legacy@services/api
baha app source add --source extra=https://git.example/extra.git
baha app source component add worker extra@services/worker
baha app source component list
baha app source path legacy --show-current
baha app source path api-source ~/dev/api
baha app source component remove worker
baha app source remove extra
```

`baha app source add` and `baha app source component add` replace an existing entry of the same identity, never duplicate it. `baha app source remove` detaches the source, its component mappings and its developer-local mapping entry; the last source of an application cannot be removed. No command in this surface creates or deletes local directories, and `baha app source path` accepts only existing ones. A local directory source keeps its absolute path in `.baseharbor/sources.yaml`; if that directory is itself a Git checkout, `status` and `update` inspect and fast-forward it under the same safety rules as mapped repositories.

## Example: map a local API checkout

Inside the generated `orders-api` repository, suppose its existing Git checkout has a configured `origin`. Capture that real repository identity and map the scaffold's component `app`:

```bash
repository_url="$(git remote get-url origin)"
baha app source init --source backend="$repository_url" --component app=backend
baha app source map backend "$PWD"
baha app source list
baha app source resolve -o json
baha app source status
baha app source update --check
```

The source identity belongs in `.baseharbor/sources.yaml`; the absolute checkout path stays developer-local. `resolve` should map component `app` to this checkout. The final command fetches upstream information and previews possible updates without moving your branch. Use `baha app source update` only when you intend the eligible clean branches to fast-forward.

For another component, add its actual source identity with another `--source` and its manifest component with another `--component`; then map that source to its checkout. Do not invent component names absent from the application contract.

## Example: inspect stack defaults

```bash
baha platform stack list
baha platform stack show go
```

This lets you inspect the built-in Go development profile before selecting `--stack go` in `app new`. Stack preferences are development configuration, not a SQL/cache provider selection.
