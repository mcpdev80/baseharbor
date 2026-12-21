#!/usr/bin/env python3
"""Select affected Go packages and in-repository dependents."""
import json
from pathlib import Path
import tempfile
import subprocess
import sys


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


def root_module_paths(files):
    """Keep only files whose package belongs to the root Go module.

    A directory below the repository root that declares its own go.mod is a
    separate Go module (for example testdata/postgres-upgrade-restore/).
    The root ``go list ./...`` never discovers packages inside such a
    module, so those files are excluded from root package selection instead
    of failing the selection as unknown. Root-module files stay fail-closed:
    anything the root listing cannot discover still raises inside select().
    """
    kept = []
    for file in files:
        directory = Path(file).parent
        nested = False
        while str(directory) not in ('', '.'):
            if (directory / 'go.mod').is_file():
                nested = True
                break
            directory = directory.parent
        if not nested:
            kept.append(file)
    return kept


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
    go_paths = [path for path in args if path.endswith(".go")]
    # Separate submodules (their own go.mod below the root) are not part of
    # the root listing; exclude them from root selection. Root-module files
    # stay fail-closed inside select().
    paths = root_module_paths(go_paths)
    modules, all_go = ((), False)
    if len(go_paths) != len(args):
        if not base:
            raise ValueError("dependency selection requires the verified comparison commit")
        modules, all_go = dependency_changes(base)
    packages = select(paths, result.stdout, module, modules, all_go)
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
