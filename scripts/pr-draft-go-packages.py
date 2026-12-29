#!/usr/bin/env python3
"""Select affected Go packages and in-repository dependents."""
import json
from pathlib import Path
import re
import tempfile
import subprocess
import sys

# Card 0430-023: the optional Core Connector transport listener is realized
# inside internal/controlplaneruntime (connector transport admission, TLS
# identity, session binding) and the directed relay it dials into lives in
# internal/connectivityrelay. A change in either package must exercise the
# package-wide tests of the other as well, so the connector transport path
# is selected as a pair instead of one owning package. The trigger stays a
# real in-module *_test.go path: the card's Connector regression inventory is
# the proof that this route executes, no product file is touched.
CONNECTOR_TRANSPORT_PAIR = ("internal/controlplaneruntime", "internal/connectivityrelay")
CONNECTOR_TRANSPORT_TEST_RE = re.compile(
    r"^internal/controlplaneruntime/connector_[a-z0-9_]*_test\.go$")


def select(changed_files, listing, module, modules=(), all_go=False):
    package_rows = []
    all_packages = set()
    prefix = module + "/"
    for line in listing.splitlines():
        name, owner, deps = line.split("|", 2)
        # Include test dependency edges through the real package owner.
        if name.endswith(".test") or (" [" in name and not owner):
            continue
        package = owner or name
        if package == module or package.startswith(prefix):
            all_packages.add(package)
            package_rows.append((package, set(deps.split())))
    source, tests = set(), set()
    for file in changed_files:
        path = Path(file)
        directory = path.parent.as_posix()
        owners = tests if path.name.endswith("_test.go") else source
        owners.add(module if directory == "." else prefix + directory)
    changed = source | tests
    unknown = changed - all_packages
    if unknown:
        raise ValueError("changed Go package not discoverable: " + ", ".join(sorted(unknown)))
    affected = {package for package, deps in package_rows
                if all_go or package in changed or not deps.isdisjoint(source)
                or any(dep == mod or dep.startswith(mod + "/") for dep in deps for mod in modules)}
    return sorted({"." if package == module else "./" + package[len(prefix):]
                   for package in affected})


def go_mod_json(path):
    return json.loads(subprocess.check_output(["go", "mod", "edit", "-json", str(path)]))


def dependency_changes(base):
    old_data = subprocess.check_output(["git", "show", base + ":go.mod"])
    with tempfile.TemporaryDirectory(prefix="baseharbor-go-mod-") as folder:
        previous = Path(folder) / "go.mod"
        previous.write_bytes(old_data)
        old, new = go_mod_json(previous), go_mod_json("go.mod")
    graph_fields = {"Require", "Replace", "Exclude"}
    global_change = any(old.get(k) != new.get(k) for k in (old.keys() | new.keys()) - graph_fields)
    modules = set()
    for key in graph_fields:
        def paths(doc):
            return {(row.get("Old") or row)["Path"]: row for row in doc.get(key) or []}
        previous, current = paths(old), paths(new)
        modules.update(key for key in previous.keys() | current.keys()
                       if previous.get(key) != current.get(key))
    sum_diff = subprocess.check_output(["git", "diff", "--unified=0", base, "HEAD", "--", "go.sum"],
                                       text=True)
    for line in sum_diff.splitlines():
        if line[:1] in ("+", "-") and not line.startswith(("+++", "---")) and len(line[1:].split()) == 3:
            modules.add(line[1:].split()[0])
    return modules, global_change


def main():
    args = sys.argv[1:]
    base = None
    if len(args) >= 2 and args[0] == "--base":
        base, args = args[1], args[2:]
    if not args:
        return
    module_line = next((line for line in Path("go.mod").read_text().splitlines()
                        if line.startswith("module ")), None)
    if not module_line:
        raise ValueError("module declaration missing")
    module = module_line.split()[1]
    result = subprocess.run(
        ["go", "list", "-test", "-f",
         '{{.ImportPath}}|{{.ForTest}}|{{join .Deps " "}}', "./..."],
        capture_output=True, text=True, check=True)
    paths = [path for path in args if path.endswith(".go")]
    # Filter to paths that belong to a Go package inside this module.  `args`
    # are repo-relative file paths (e.g. "cmd/baha/main.go").  The Go module
    # path ("github.com/mcpdev80/baseharbor") must never be used as a path
    # prefix because it would filter out every in-tree file.  Instead we check
    # that the file actually lives under a directory that `go list` reports as
    # a real (non-test-variant) package of this module.
    # Build set of repo-relative directories that are real packages of this
    # module, excluding .test variants which are not source directories.
    module_pkg_dirs = set()
    for line in result.stdout.splitlines():
        parts = line.split("|", 2)
        if len(parts) < 2:
            continue
        import_path = parts[0]
        for_test = parts[1]
        # Skip test variants (they have ForTest set) and .test suffixes.
        if import_path.endswith(".test") or for_test:
            continue
        if import_path == module or import_path.startswith(module + "/"):
            rel = import_path[len(module):].lstrip("/")
            module_pkg_dirs.add(rel if rel else ".")
    # Keep only paths whose parent directory is a known package directory.
    # Also accept paths in the module root (parent == ".") since the module
    # root package is identified by the bare module path in module_pkg_dirs.
    # Resolve the parent with as_posix() so Windows-style separators are never
    # compared against the repo-relative posix package dirs.
    paths = [path for path in paths
             if Path(path).parent.as_posix() in module_pkg_dirs]
    modules, all_go = ((), False)
    # A Go source outside the module (for example a workflow-only runner under
    # .github/workflows/<tool>) is filtered out of `paths`, but it is still a
    # Go file that must not trigger product dependency selection. Only a
    # non-Go path (a workflow YAML, a script, ...) that cannot belong to any
    # Go package demands the verified base commit to reason about dependency
    # changes. Replacing the `len(paths) != len(args)` count with an explicit
    # non-Go check keeps module-external .go files from raising the --base
    # error, while still requiring the base for genuinely un-classifiable paths.
    if any(not p.endswith(".go") for p in args):
        if not base:
            raise ValueError("dependency selection requires the verified comparison commit")
        modules, all_go = dependency_changes(base)
    packages = select(paths, result.stdout, module, modules, all_go)
    if paths and any(CONNECTOR_TRANSPORT_TEST_RE.match(path) for path in paths):
        prefix = module + "/"
        discoverable = set()
        for line in result.stdout.splitlines():
            import_path, for_test, _ = line.split("|", 2)
            if import_path.endswith(".test") or for_test:
                continue
            if import_path == module or import_path.startswith(prefix):
                discoverable.add(import_path)
        for package in CONNECTOR_TRANSPORT_PAIR:
            if module + "/" + package not in discoverable:
                raise ValueError("connector transport pair package not discoverable: " + package)
            relative = "./" + package
            if relative not in packages:
                packages.append(relative)
        packages = sorted(set(packages))
    if not packages and paths:
        raise ValueError("no affected Go packages; refusing false green")
    if packages:
        print("\n".join(packages))


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        print(f"Affected Go package selection failed: {error}", file=sys.stderr)
        sys.exit(1)
