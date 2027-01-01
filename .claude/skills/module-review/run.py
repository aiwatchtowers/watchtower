#!/usr/bin/env python3
"""Work list, status and validation of a module review run.

  plan      turn the module map (docs/modules.md) into review units (units.json, units/)
  status    list the results that are missing or invalid
  check     validate one result file
  fail      give up one role of a unit
  coverage  turn the output of `go test -cover` into coverage.json

The files in the run folder are the only record of progress. Python 3.9,
standard library only. Tests: scripts/tests/test-module-review.sh.
"""
import argparse
import json
import os
import re
import subprocess
import sys

LEVEL_ROLES = {"C1": ["danger", "truth"], "C2": ["full"], "C3": ["light"], "C4": []}
CROSS_ROLES = ("ui", "seam", "architecture")
WAVE_LEVEL = {"c1": "C1", "c2": "C2", "c3": "C3"}
PILOT = {
    "internal/dbkey", "internal/secretstore", "internal/purge", "internal/ownerconfirm",
    "internal/workbenchgit", "WatchtowerDesktop/Sources/Views/Connections",
}
PILOT_PARTS = {"Sources and connections", "Privacy, security and control"}
SEVERITIES = ("Critical", "High", "Medium", "Low")
VERDICTS = ("confirmed", "rejected", "unproven")
KNOWN_RE = re.compile(r"(open|accepted|rejected|fixed):\S.*")
FINDING_FIELDS = (
    "id", "check", "severity", "location", "claim", "scenario", "evidence", "fix", "test")

# Heading of a map table -> the folder its module names start from.
GO_BASE = "internal/"
BASES = {
    "Mac app: targets": "WatchtowerDesktop/Sources/",
    "Mac app: WatchtowerCore": "WatchtowerDesktop/Sources/WatchtowerCore/",
    "Mac app: services": "WatchtowerDesktop/Sources/Services/",
    "Mac app: screens": "WatchtowerDesktop/Sources/Views/",
    "Shared package: WatchtowerKit": "WatchtowerKit/Sources/",
    "Shared packages: chat and interface": "",
    "iPhone app": "WatchtowerMobile/Sources/",
    "iPhone app extensions": "WatchtowerMobile/",
    "Swift packages: project files": "",
}
# The empty base (the repository root) comes last and catches everything else.
KNOWN_BASES = sorted([GO_BASE] + list(BASES.values()), key=len, reverse=True)
# Where a folder of a part's "Swift and others" line can start, in this order.
PART_BASES = ("WatchtowerDesktop/Sources/", "WatchtowerDesktop/Sources/WatchtowerCore/", "")
# Folder with one module per screen -> the prefix of the names of its ui units.
SCREENS = {
    "WatchtowerDesktop/Sources/Views/": "ui-", "WatchtowerMobile/Sources/Features/": "ui-iphone-",
    "WatchtowerChat/Sources/ChatUI": "ui-chatui",
}
SKIPPED_FOLDERS = {"docs", ".claude", ".agents", ".watchtower", "assets", "spikes"}
CODE_SUFFIXES = (".go", ".swift", ".js", ".mjs", ".ts", ".sh", ".py", ".yml", ".rb", ".sql")
# Pinned dependencies and app rights. Inside a package they belong to its project files.
PROJECT_SUFFIXES = (".resolved", ".entitlements")

MODULE_HEADER = ["Module", "Level", "Data", "Effects"]
FOLDER_HEADER = ["Folder", "Level"]


class Problem(Exception):
    """An error to show to the user without a traceback."""


# Files

def read_json(path):
    try:
        with open(path, "rb") as f:
            return json.loads(f.read().decode("utf-8"))
    except RecursionError:
        raise ValueError("nested too deeply") from None


def write_json(path, data):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    tmp = "%s.tmp%d" % (path, os.getpid())
    try:
        with open(tmp, "w", encoding="utf-8") as f:
            json.dump(data, f, indent=1, ensure_ascii=False)
            f.write("\n")
        os.replace(tmp, path)
    finally:
        if os.path.exists(tmp):
            os.remove(tmp)


def read_text(path):
    with open(path, encoding="utf-8", errors="replace") as f:
        return f.read()


def count_lines(path):
    with open(path, "rb") as f:
        data = f.read()
    return data.count(b"\n") + (1 if data and not data.endswith(b"\n") else 0)


# The map

def cells_of(line):
    line = line.strip()
    if not line.startswith("|"):
        return None
    return [c.strip().replace("\\|", "|") for c in re.split(r"(?<!\\)\|", line)[1:-1]]


def read_map(path):
    """Returns the modules of the map in its order, the uncovered top folders last."""
    modules, top = [], []
    heading, header, base = "", None, ""
    for number, line in enumerate(read_text(path).splitlines(), 1):
        title = re.match(r"#+\s+(.*)", line)
        if title:
            heading, header = title.group(1).strip(), None
            continue
        cells = cells_of(line)
        if cells is None:
            header = None
            continue
        if header is None:
            header = cells
            if cells[:4] == MODULE_HEADER:
                if heading.endswith(": Go"):
                    base = GO_BASE
                elif heading in BASES:
                    base = BASES[heading]
                else:
                    raise Problem("%s:%d: a module table under an unknown heading: %r"
                                  % (path, number, heading))
            continue
        is_module = header[:4] == MODULE_HEADER
        is_folder = heading == "Top level" and header[:2] == FOLDER_HEADER
        if not (is_module or is_folder) or not "".join(cells).strip("-: "):
            continue
        names = re.findall(r"`([^`]+)`", cells[0])
        if len(cells) != len(header) or not names or cells[1] not in LEVEL_ROLES:
            raise Problem("%s:%d: a table row that cannot be read: %s" % (path, number, line))
        if is_folder:
            top.append((names, cells[1]))
            continue
        row = {k: "" if v == "-" else v for k, v in zip(header, cells)}
        name = names[0].strip("/")
        module_path = base + name
        loose = "(loose files)" in cells[0]
        if loose and base.endswith("/" + name + "/"):
            module_path = base.rstrip("/")
        modules.append(new_module(
            name, module_path, cells[1], heading, data=row["Data"], effects=row["Effects"],
            worst=row.get("Worst mistake", ""), protected=row.get("Protected by", ""),
            loose=loose))
    if not modules:
        raise Problem("%s: no module table found" % path)
    for names, level in top:
        folders = [n.strip("/") for n in names if n.endswith("/")]
        if not folders or SKIPPED_FOLDERS.intersection(folders):
            continue
        inside = [m["path"] for m in modules] + [b for b in KNOWN_BASES if b]
        if any(p.startswith(folders[0] + "/") for p in inside):
            continue
        module = new_module(folders[0], folders[0], level, "Top level")
        module["also"] = [n.strip("/") for n in names if n.strip("/") != folders[0]]
        modules.append(module)
    seen = set()
    for m in modules:
        if m["path"] in seen:
            raise Problem("%s: %s is listed twice" % (path, m["path"]))
        seen.add(m["path"])
    return modules


def read_parts(path, present):
    """Returns ([{"name", "iphone", "go", "paths"}], [names found nowhere]) of the map's
    "Business parts"; present holds every tracked file and folder."""
    parts, where, lost = [], {}, []
    inside, part, header = False, None, None
    for number, line in enumerate(read_text(path).splitlines(), 1):
        title = re.match(r"(#+)\s+(.*)", line)
        if title and len(title.group(1)) <= 2:
            inside, part = title.group(2).strip() == "Business parts", None
        elif title and inside:
            part = {"name": title.group(2).strip(), "go": None, "other": [], "folders": []}
            parts.append((number, part))
        if not inside or title:
            header = None
            continue
        cells = cells_of(line)
        if cells is None:
            header = None
        elif header is None:
            header = cells
        elif part is None and "Where" in header and len(cells) == len(header) \
                and set(cells[0]) - set(":- "):
            where[re.sub(r"\[(.*?)\]\(.*?\)", r"\1", cells[0])] = cells[header.index("Where")]
        if part is None:
            continue
        if line.startswith("- **Go:**"):
            part["go"] = [n.strip("/") for n in re.findall(r"`([^`]+)`", line)]
        elif line.startswith("- **Other:**"):
            part["other"] = [n.strip("/") for n in re.findall(r"`([^`]+)`", line)]
        elif line.startswith("- **Swift and others:**"):
            text = re.sub(r"\([^)]*\)|`", "", line.split(":**", 1)[1])
            for group in text.split(";"):
                names = [n.strip().strip("/") for n in group.split(",") if n.strip()]
                prefix = names[0].rpartition("/")[0] if names else ""
                part["folders"] += names[:1] + [os.path.join(prefix, n) for n in names[1:]]

    alone = set(where) - {part["name"] for _, part in parts}
    if alone:
        raise Problem("%s: no section for the business part %r" % (path, min(alone)))
    out = []
    for number, part in parts:
        if part["name"] not in where or part["go"] is None:
            raise Problem("%s:%d: the part %r has no row in the table of parts, or no Go line"
                          % (path, number, part["name"]))
        go = [n for n in part["go"] if GO_BASE + n in present]
        lost += [n for n in part["go"] if n not in go]
        lost += [n for n in part["other"] if n not in present]
        paths = [GO_BASE + n for n in go] \
            + [n for n in part["other"] if n in present and not left_out(n)]
        for folder in part["folders"]:
            found = [b + folder for b in PART_BASES if b + folder in present][:1]
            paths += [p for p in found if p not in paths]
            lost += [] if found else [folder]
        out.append({"name": part["name"], "iphone": "iPhone" in where[part["name"]],
                    "go": bool(go), "paths": paths})
    return out, lost


def new_module(name, path, level, group, data="", effects="", worst="", protected="",
               loose=False):
    return {
        "name": name, "path": path, "level": level, "group": group, "data": data,
        "effects": effects, "worst": worst, "protected": protected,
        "loose": loose,  # takes only the files that lie directly in its folder
        "also": [], "files": [], "tests": [],
    }


# The repository

def git(repo, *args):
    p = subprocess.run(["git", "--no-optional-locks", "-C", repo] + list(args),
                       stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if p.returncode != 0:
        raise Problem("git %s in %s: %s"
                      % (args[0], repo, os.fsdecode(p.stderr).strip() or "failed"))
    return os.fsdecode(p.stdout)


def changed_files(repo):
    """Changed or staged tracked files, as git status prints them."""
    return git(repo, "status", "--porcelain", "--untracked-files=no").strip()


def tracked_files(repo):
    """Tracked regular files; symlinks and submodules are left out."""
    files = []
    for entry in git(repo, "ls-files", "-s", "-z").split("\0"):
        if entry:
            meta, path = entry.split("\t", 1)
            if meta.startswith("100"):
                files.append(path)
    return sorted(set(files))


def is_test(path):
    parts = path.split("/")
    return (path.endswith("_test.go") or "Tests" in parts or "tests" in parts
            or ".test." in parts[-1])


def parents(path):
    """The path itself, then every folder above it up to the first one."""
    while path:
        yield path
        path = os.path.dirname(path)


def left_out(path):
    parts = path.split("/")
    return parts[0] in SKIPPED_FOLDERS or "testdata" in parts


def find_owner(path, owners):
    """(module, None), or (None, the folder a module for the path has to be added in)."""
    base = next(b for b in KNOWN_BASES if path.startswith(b))
    for p in parents(path):
        module = owners.get(p)
        if module and module["loose"] and os.path.dirname(path) != p \
                and not path.endswith(PROJECT_SUFFIXES):
            return None, max(p + "/", base, key=len)
        if module:
            return module, None
    return None, base


def assign_files(modules, tracked):
    """Puts every code file into its module; returns the modules it had to add."""
    owners = {p: m for m in modules for p in [m["path"]] + m["also"]}
    # Apart from owners: an added folder must not take in the files of another
    # base below it, or a new module there would never be named.
    unmapped = {}

    def added(path, base):
        first, below, _ = path[len(base):].partition("/")
        # A file that lies in the base itself: the module is the base folder.
        folder = base + first if below or not base else base.rstrip("/")
        if folder not in unmapped:
            name = folder[len(GO_BASE):] if folder.startswith(GO_BASE) else folder
            unmapped[folder] = new_module(name, folder, "C2", "Not in the map")
        return unmapped[folder]

    code = [f for f in tracked if f.endswith(CODE_SUFFIXES + PROJECT_SUFFIXES) and not left_out(f)]
    for path in code:
        if not is_test(path):
            module, base = find_owner(path, owners)
            (module or added(path, base))["files"].append(path)
    owners.update(unmapped)
    for path in code:
        # Swift tests have no module; the reviewer searches for them.
        if is_test(path) and not path.endswith(".swift"):
            module, base = find_owner(path, owners)
            if module is None and path.endswith("_test.go"):
                module = added(path, base)
            if module:
                module["tests"].append(path)
    return list(unmapped.values())


def not_taken(modules, tracked):
    """How many tracked files no module holds, by kind."""
    held = {f for m in modules for f in m["files"] + m["tests"]}
    counts = {}
    for path in tracked:
        if path in held or left_out(path):
            continue
        if path.endswith(".swift") and is_test(path):
            kind = "Swift tests"
        else:
            kind = os.path.splitext(path)[1] or os.path.basename(path)
        counts[kind] = counts.get(kind, 0) + 1
    return dict(sorted(counts.items(), key=lambda c: (-c[1], c[0])))


# Units

def slices(module, repo, limit):
    """Cuts a module into [(files, lines)] by file, in path order."""
    out = []
    for path in module["files"]:
        lines = count_lines(os.path.join(repo, path))
        if out and out[-1][1] + lines <= limit:
            out[-1] = (out[-1][0] + [path], out[-1][1] + lines)
        else:
            out.append(([path], lines))
    return out


def tests_of(module, files):
    """Go tests follow their package; the others go to every unit of the module."""
    all_packages = {os.path.dirname(f) for f in module["files"]}
    here = {os.path.dirname(f) for f in files}
    return [t for t in module["tests"]
            if not t.endswith("_test.go") or os.path.dirname(t) not in all_packages
            or os.path.dirname(t) in here]


def slug(text):
    return re.sub(r"[^a-z0-9]+", "-", text.lower()).strip("-")


def add_unit(units, name, level, group, modules, files, tests, lines, roles):
    uid, n, used = name, 1, {u["id"] for u in units}
    while uid in used:
        n += 1
        uid = "%s-%d" % (name, n)
    units.append({
        "id": uid, "level": level, "group": group,
        "modules": [{k: m[k] for k in ("name", "path", "data", "effects", "worst", "protected")}
                    for m in modules],
        "files": files, "tests": tests, "lines": lines, "roles": roles,
    })


def build_units(modules, repo, limit):
    units, groups = [], {}
    for m in modules:
        groups.setdefault((m["group"], m["level"]), []).append(m)

    def add(level, group, name, members, files, tests, lines):
        add_unit(units, slug("%s-%s" % (level, name)), level, group, members, files, tests,
                 lines, LEVEL_ROLES[level])

    for (group, level), members in groups.items():
        pack = None  # the open unit of small modules: [modules, files, tests, lines]

        def close():
            if pack:
                add(level, group, pack[0][0]["name"], *pack)

        for m in members:
            parts = slices(m, repo, limit)
            if len(parts) > 1:
                close()
                pack = None
                for files, lines in parts:
                    add(level, group, m["name"], [m], files, tests_of(m, files), lines)
                continue
            files, lines = parts[0]
            if pack and pack[3] + lines > limit:
                close()
                pack = None
            if pack is None:
                pack = [[], [], [], 0]
            pack = [pack[0] + [m], pack[1] + files, pack[2] + m["tests"], pack[3] + lines]
        close()
    return units


def add_ui_units(units, modules, repo, limit):
    """One unit per screen module; a large one is cut like any other module."""
    for m in modules:
        for base, prefix in SCREENS.items():
            if m["path"] == base or (base.endswith("/") and m["path"].startswith(base)):
                name = prefix + slug(m["path"][len(base):])
                for files, lines in slices(m, repo, limit):
                    add_unit(units, name, m["level"], m["group"], [m], files,
                             tests_of(m, files), lines, ["ui"])


def ui_as_code(units, repo):
    """The SwiftUI files that a module unit holds and no ui unit does."""
    screens = {f for u in units if u["roles"] == ["ui"] for f in u["files"]}
    rest = {f for u in units for f in u["files"] if f.endswith(".swift")} - screens
    return sorted(f for f in rest if re.search(
        r"^(@\w+ )*import SwiftUI\b", read_text(os.path.join(repo, f)), re.M))


def parts_of_wave(parts, modules, wave, full):
    """The parts whose seams this wave checks. A part has modules of several levels;
    c1, c2 and c3 take it once, with its most dangerous one."""
    def touched(some):
        return {p for m in some for f in m["files"] for p in parents(f)}

    if wave in WAVE_LEVEL:
        done = touched(m for m in modules if m["level"] < WAVE_LEVEL[wave])
        parts = [p for p in parts if not done.intersection(p["paths"])]
    elif wave == "pilot":
        parts = [p for p in parts if p["name"] in PILOT_PARTS]
    now = touched(full)
    return [p for p in parts if now.intersection(p["paths"])]


def add_seam_units(units, parts, modules):
    """Up to three jobs for each part. A job names no files: the part is where the
    agent starts, the whole code is where it looks."""
    by_path = {m["path"]: m for m in modules}
    for part in parts:
        members = [by_path.get(p) or new_module(p, p, "", "") for p in part["paths"]]
        for job, exists in (("go-swift", part["go"]), ("mac-iphone", part["iphone"]),
                            ("writers", True)):
            if exists:
                add_unit(units, "seam-%s-%s" % (slug(part["name"]), job), "", job, members,
                         [], [], 0, ["seam"])


# Who uses a C4 module

def go_module_name(repo):
    path = os.path.join(repo, "go.mod")
    found = re.search(r'^module\s+"?([^\s"]+)', read_text(path), re.M) \
        if os.path.exists(path) else None
    if not found:
        raise Problem("%s: no module name" % path)
    return found.group(1)


def go_imports(text):
    head = re.split(r"^(?:func|type|var|const)\b", text, maxsplit=1, flags=re.M)[0]
    spec = r'[ \t]*(?:[\w.]+[ \t]+)?"([^"]+)"'
    found = set(re.findall(r"^import" + spec, head, re.M))
    for block in re.findall(r"^import\s*\((.*?)^\)", head, re.M | re.S):
        found.update(re.findall("^" + spec, block, re.M))
    return found


# Top-level types only: a nested `Kind` or `State` has a namesake everywhere.
SWIFT_TYPE = re.compile(
    r"^(?:@\w+(?:\([^)\n]*\))?\s+|[a-z]+(?:\([a-z]+\))?[ \t]+)*?"
    r"(?:class|struct|enum|actor|protocol|typealias)[ \t]+([A-Z]\w*)", re.M)


def swift_code(path):
    return re.sub(r"^\s*//.*$", "", read_text(path), flags=re.M)


def swift_types(text):
    return {m.group(1) for m in SWIFT_TYPE.finditer(text)
            if not re.search(r"\b(?:file)?private\b", m.group(0))}


def count_importers(modules, repo, tracked):
    """[{"name", "path", "importers"}] of the given C4 modules."""
    code = [f for f in tracked if not is_test(f) and not left_out(f)]
    go_files = {m["path"]: [f for f in m["files"] if f.endswith(".go")] for m in modules}
    swift_files = {m["path"]: [f for f in m["files"] if f.endswith(".swift")] for m in modules}

    imported_by = {}  # import path -> packages
    if any(go_files.values()):
        prefix = go_module_name(repo)
        for f in code:
            if f.endswith(".go"):
                for name in go_imports(read_text(os.path.join(repo, f))):
                    imported_by.setdefault(name, set()).add(os.path.dirname(f))
    words = {}  # Swift file -> identifiers in it
    if any(swift_files.values()):
        for f in code:
            if f.endswith(".swift"):
                words[f] = set(re.findall(r"\b[A-Z]\w*", swift_code(os.path.join(repo, f))))

    out = []
    for m in modules:
        importers = None
        if go_files[m["path"]]:
            own = {os.path.dirname(f) for f in go_files[m["path"]]}
            users = set()
            for package in own:
                users |= imported_by.get("%s/%s" % (prefix, package), set())
            importers = len(users - own)
        elif swift_files[m["path"]]:
            types = set()
            for f in swift_files[m["path"]]:
                types |= swift_types(swift_code(os.path.join(repo, f)))
            if types:
                importers = sum(1 for f, names in words.items()
                                if not f.startswith(m["path"] + "/") and names & types)
        out.append({"name": m["name"], "path": m["path"], "importers": importers})
    return out


# Commands

def pick_modules(modules, wave, names):
    if wave in WAVE_LEVEL:
        # C4 has no reviewer; its numbers go with the last wave.
        levels = (WAVE_LEVEL[wave], "C4") if wave == "c3" else (WAVE_LEVEL[wave],)
        return [m for m in modules if m["level"] in levels]
    if wave == "pilot":
        absent = PILOT - {m["path"] for m in modules}
        if absent:
            raise Problem("the pilot modules are not in the map: %s" % ", ".join(sorted(absent)))
        return [m for m in modules if m["path"] in PILOT]
    picked = set()
    for name in names:
        wanted = name.strip("/")
        found = [m["path"] for m in modules if m["path"] == wanted] \
            or [m["path"] for m in modules if m["name"] == wanted]
        if not found:
            raise Problem("no module %r in the map or in the code" % name)
        if len(found) > 1:
            raise Problem("%r names several modules, give a path: %s" % (name, ", ".join(found)))
        picked.add(found[0])
    return [m for m in modules if m["path"] in picked]


def go_packages(modules):
    return sorted({os.path.dirname(f) or "." for m in modules for f in m["files"] + m["tests"]
                   if f.endswith(".go")})


def role_lines(units, role):
    return sum(u["lines"] for u in units if role in u["roles"])


def cmd_plan(args):
    if (args.wave == "modules") != bool(args.module):
        raise Problem("--module goes with --wave modules, and only with it")
    if args.architecture and args.wave != "modules":
        raise Problem("--architecture goes with --wave modules; c2 has this unit anyway")
    if args.limit < 1:
        raise Problem("--limit must be at least 1")
    units_path = os.path.join(args.run, "units.json")
    if os.path.exists(units_path):
        raise Problem("%s already exists; a run is planned once" % units_path)

    modules = read_map(args.map)
    repo = git(args.repo, "rev-parse", "--show-toplevel").rstrip("\n")
    commit = git(repo, "rev-parse", "HEAD").strip()
    changed = changed_files(repo)
    if changed:
        raise Problem("the worktree %s has changed files; plan a clean checkout:\n%s"
                      % (repo, changed))
    tracked = tracked_files(repo)
    present = {p for f in tracked for p in parents(f)}
    missing = [m for m in modules if m["path"] not in present]
    unmapped = assign_files(modules, tracked)
    parts, lost = read_parts(args.map, present)
    lost = [n for n in dict.fromkeys(lost) if n not in {m["name"] for m in missing}]

    picked = [m for m in pick_modules(modules + unmapped, args.wave, args.module)
              if m["path"] in present]
    read = [m for m in picked if m["level"] != "C4"]
    empty = [m for m in read if not m["files"]]
    rest = not_taken(modules + unmapped, tracked)
    unread = [m for m in picked if m["level"] == "C4"]
    full = [m for m in read if m["files"]]
    units = build_units(full, repo, args.limit)
    add_ui_units(units, full, repo, args.limit)
    add_seam_units(units, parts_of_wave(parts, modules + unmapped, args.wave, full),
                   modules + unmapped)
    if args.wave == "c2" or (args.architecture and picked):
        # Only c2 gives no modules: that means the whole code base.
        add_unit(units, "architecture", "", "architecture",
                 picked if args.architecture else [], [], [], 0, ["architecture"])
    for u in units:  # a copy of each unit for its agents
        write_json(os.path.join(args.run, "units", u["id"] + ".json"), dict(u, commit=commit))
    write_json(units_path, {
        "commit": commit, "wave": args.wave, "repo": repo, "units": units,
        "unmapped": [m["name"] for m in unmapped], "missing": [m["name"] for m in missing] + lost,
        "unread": count_importers(unread, repo, tracked),
        "empty": [{"path": m["path"], "level": m["level"]} for m in empty],
        "go_packages": go_packages(picked), "not_taken": rest,
        "ui_as_code": ui_as_code(units, repo),
    })
    print("%d units, %d lines, %d modules not read (C4)"
          % (len(units), sum(u["lines"] for u in units if u["roles"] != ["ui"]), len(unread)))
    for role in dict.fromkeys(r for u in units for r in u["roles"]):
        print("role %s: %d results, %d lines"
              % (role, sum(role in u["roles"] for u in units), role_lines(units, role)))
    if not parts:
        print("no business parts in the map: no seam units")
    if lost:
        print("in a business part, not in the code: %s" % ", ".join(lost))
    for title, some in (("not in the map", unmapped), ("in the map, not in the code", missing),
                        ("no code files of its own", empty)):
        if some:
            print("%s: %s" % (title, ", ".join(m["path"] for m in some)))
    for kind, count in rest.items():
        print("not taken: %d %s" % (count, kind))


class Run:
    """A planned run: units.json and the results beside it."""

    def __init__(self, folder):
        self.folder = os.path.realpath(folder)
        path = os.path.join(self.folder, "units.json")
        try:
            self.data = read_json(path)
            self.commit, self.repo = self.data["commit"], self.data["repo"]
            self.units = {u["id"]: u for u in self.data["units"]}
            self.tracked = None  # filled by the first location
        except (OSError, ValueError, KeyError, TypeError) as e:
            raise Problem("%s cannot be read: %r" % (path, e)) from None

    def need_repo(self):
        """Locations hold only in a clean worktree at the commit of the run."""
        again = "create it again at %s" % self.commit
        if not os.path.isdir(self.repo):
            raise Problem("the worktree %s is gone; %s" % (self.repo, again))
        try:
            head = git(self.repo, "rev-parse", "HEAD").strip()
            changed = changed_files(self.repo)
        except Problem as e:
            raise Problem("%s; %s" % (e, again)) from None
        if head != self.commit:
            raise Problem("the worktree %s is at %s; %s" % (self.repo, head, again))
        if changed:
            raise Problem("the worktree %s has changed files; %s:\n%s"
                          % (self.repo, again, changed))

    def raw_path(self, unit, role):
        return os.path.join(self.folder, "raw", "%s.%s.json" % (unit, role))

    def verdicts_path(self, unit):
        return os.path.join(self.folder, "verdicts", unit + ".json")

    def failed_path(self, unit, role):
        return os.path.join(self.folder, "failed", "%s.%s.json" % (unit, role))

    def location_error(self, location):
        path, _, line = location.rpartition(":")
        if not path or not re.fullmatch(r"[0-9]{1,9}", line):
            return "not path:line"
        if os.path.isabs(path) or "\0" in path:
            return "not a path inside the repository"
        try:
            os.fsencode(path)  # a lone surrogate names no file
            full = os.path.realpath(os.path.join(self.repo, path))
        except ValueError:
            return "not a path inside the repository"
        if not full.startswith(os.path.realpath(self.repo) + os.sep):
            return "outside the repository"
        if not os.path.isfile(full):
            return "no such file"
        if self.tracked is None:
            self.tracked = set(tracked_files(self.repo))
        if os.path.normpath(path) not in self.tracked:
            return "not in the commit under this name"
        total = count_lines(full)
        if not 1 <= int(line) <= total:
            return "the file has %d lines" % total
        return None

    def check_item(self, item, where, fields, errors):
        """Checks required texts and the location; returns False for a non-object."""
        if not isinstance(item, dict):
            errors.append("%s: not an object" % where)
            return False
        for name in fields:
            value = item.get(name)
            if not isinstance(value, str) or not value.strip():
                errors.append("%s: %s is empty or not a text" % (where, name))
            elif name == "location":
                problem = self.location_error(value)
                if problem:
                    errors.append("%s: location %r: %s" % (where, value, problem))
        return True

    def load(self, path, unit, role, errors):
        """The top level of a result file, or None."""
        try:
            data = read_json(path)
        except (OSError, ValueError) as e:
            errors.append("cannot be read as JSON: %s" % e)
            return None
        if not isinstance(data, dict):
            errors.append("the top level is not an object")
            return None
        wanted = {"commit": self.commit, "unit": unit}
        if role:
            wanted["role"] = role
        for name, value in wanted.items():
            if data.get(name) != value:
                errors.append("%s is %r, must be %r" % (name, data.get(name), value))
        return data

    def items(self, data, name, errors):
        value = data.get(name)
        if isinstance(value, list):
            return value
        errors.append("%s is missing or not a list" % name)
        return []

    def check_raw(self, unit, role):
        """Returns (errors, findings) of one reviewer's file."""
        errors, seen = [], set()
        data = self.load(self.raw_path(unit, role), unit, role, errors)
        if data is None:
            return errors, []
        findings = self.items(data, "findings", errors)
        for i, f in enumerate(findings, 1):
            where = "finding %d" % i
            if not self.check_item(f, where, FINDING_FIELDS, errors):
                continue
            fid, severity, known = f.get("id"), f.get("severity"), f.get("known")
            if isinstance(fid, str) and fid.strip():
                if not re.fullmatch(re.escape(role) + r"-[1-9][0-9]*", fid):
                    errors.append("%s: id %r is not %s-<number>" % (where, fid, role))
                if fid in seen:
                    errors.append("%s: id %r is repeated" % (where, fid))
                seen.add(fid)
            if isinstance(severity, str) and severity.strip() and severity not in SEVERITIES:
                errors.append("%s: unknown severity %r" % (where, severity))
            if not isinstance(known, str) or (known and not KNOWN_RE.fullmatch(known)):
                errors.append("%s: known %r is neither empty nor <disposition>:<KEY>"
                              % (where, known))
        for i, text in enumerate(self.items(data, "not_reviewed", errors), 1):
            if not isinstance(text, str) or not text.strip():
                errors.append("not_reviewed %d: empty or not a text" % i)
        for i, seen_test in enumerate(self.items(data, "tests_seen", errors), 1):
            where = "tests_seen %d" % i
            if not self.check_item(seen_test, where, ("case",), errors):
                continue
            if not isinstance(seen_test.get("test"), str):
                errors.append("%s: test is not a text" % where)
            paths = [m["path"] for m in self.units[unit]["modules"]]
            if role not in CROSS_ROLES and seen_test.get("module") not in paths:
                errors.append("%s: module is not one of %s" % (where, ", ".join(paths)))
        return errors, findings

    def valid_findings(self, unit):
        """Finding ids of the unit's valid raw files, and the newest mtime of these files."""
        ids, newest = [], 0
        for role in self.units[unit]["roles"]:
            errors, findings = self.check_raw(unit, role)
            if not errors:
                ids += [f["id"] for f in findings]
                newest = max(newest, os.stat(self.raw_path(unit, role)).st_mtime_ns)
        return ids, newest

    def check_verdicts(self, unit):
        errors, seen = [], []
        data = self.load(self.verdicts_path(unit), unit, None, errors)
        if data is None:
            return errors
        wanted, newest = self.valid_findings(unit)
        if os.stat(self.verdicts_path(unit)).st_mtime_ns < newest:
            errors.append("older than the findings")
        for i, v in enumerate(self.items(data, "verdicts", errors), 1):
            where = "verdict %d" % i
            if not self.check_item(v, where, ("id", "verdict", "reason", "location"), errors):
                continue
            vid, verdict = v.get("id"), v.get("verdict")
            if isinstance(verdict, str) and verdict.strip() and verdict not in VERDICTS:
                errors.append("%s: unknown verdict %r" % (where, verdict))
            if isinstance(vid, str) and vid.strip():
                if vid not in wanted:
                    errors.append("%s: no valid finding %r" % (where, vid))
                if vid in seen:
                    errors.append("%s: a second verdict for %r" % (where, vid))
                seen.append(vid)
        errors += ["no verdict for %r" % i for i in wanted if i not in seen]
        return errors

    def check_file(self, path):
        folder, name = os.path.split(os.path.realpath(path))
        if folder == os.path.join(self.folder, "verdicts") and name.endswith(".json"):
            unit = name[:-len(".json")]
            if unit not in self.units:
                return ["unknown unit %r" % unit]
            return self.check_verdicts(unit)
        parts = name.split(".")
        if folder != os.path.join(self.folder, "raw") or len(parts) != 3 or parts[2] != "json":
            return ["not raw/<unit>.<role>.json or verdicts/<unit>.json of this run"]
        unit, role = parts[:2]
        if unit not in self.units:
            return ["unknown unit %r" % unit]
        if role not in self.units[unit]["roles"]:
            return ["unit %s has no role %r" % (unit, role)]
        return self.check_raw(unit, role)[0]


def cmd_check(args):
    run = Run(args.run)
    run.need_repo()
    errors = run.check_file(args.file)
    for e in errors:
        print("%s: %s" % (args.file, e))
    return 1 if errors else 0


def cmd_status(args):
    run = Run(args.run)
    run.need_repo()
    todo, done, failed = [], 0, []

    def note(unit, role, valid):
        nonlocal done
        path = run.failed_path(unit, role)
        if valid:
            done += 1
        elif os.path.exists(path):
            try:
                reason = str(read_json(path)["reason"])
            except (OSError, ValueError, KeyError, TypeError):
                reason = "(the reason cannot be read)"
            failed.append("failed %s %s %s" % (unit, role, reason))
        else:
            todo.append("todo %s %s" % (unit, role))
            return False
        return True

    for unit, data in run.units.items():
        found, settled = False, True
        for role in data["roles"]:
            errors, findings = run.check_raw(unit, role)
            settled = note(unit, role, not errors) and settled
            found = found or bool(findings and not errors)
        if settled and found:
            note(unit, "verdicts", not run.check_verdicts(unit))
    for line in todo + ["done %d of %d" % (done, done + len(todo))] + failed:
        print(line)


def cmd_fail(args):
    run = Run(args.run)
    if args.unit not in run.units:
        raise Problem("unknown unit %r" % args.unit)
    if args.role not in run.units[args.unit]["roles"] + ["verdicts"]:
        raise Problem("unit %s has no role %r" % (args.unit, args.role))
    reason = " ".join(args.reason.split())
    if not reason:
        raise Problem("--reason is empty")
    write_json(run.failed_path(args.unit, args.role), {
        "commit": run.commit, "unit": args.unit, "role": args.role, "reason": reason})


def cover_line(line):
    """(package, result) of one line of `go test -cover` output, or None."""
    found = re.match(r"(ok  |FAIL|\?   |)\t(\S+)(.*)", line)
    if not found:
        return None
    mark, package, rest = found.groups()
    if mark == "FAIL":
        return package, {"percent": None, "reason": "failed"}
    if mark == "ok  ":
        percent = re.search(r"\tcoverage: ([0-9.]+)% of statements", rest)
        if percent:
            return package, {"percent": float(percent.group(1))}
        if "\tcoverage: [no statements]" in rest:
            return package, {"percent": None, "reason": "no statements"}
        return None
    if "[no test files]" in rest or "\tcoverage: " in rest:
        return package, {"percent": None, "reason": "no test files"}
    return None


def cmd_coverage(args):
    run = Run(args.run)
    packages = run.data.get("go_packages", [])
    log = read_text(args.log)
    passed = [line for line in log.splitlines() if line.startswith("ok  \t")]
    if passed and not any("\tcoverage: " in line for line in passed):
        raise Problem("%s: no coverage in it; run go test with -cover" % args.log)
    results = dict(filter(None, map(cover_line, log.splitlines())))
    prefix = go_module_name(run.repo) if packages else ""
    out = {}
    for package in packages:
        name = prefix if package == "." else "%s/%s" % (prefix, package)
        out[package] = results.get(name, {"percent": None, "reason": "not run"})
    write_json(os.path.join(run.folder, "coverage.json"), out)
    measured = sum(1 for r in out.values() if r["percent"] is not None)
    print("measured %d of %d packages" % (measured, len(out)))


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    commands = parser.add_subparsers(dest="command", required=True)

    def command(name, func, text):
        p = commands.add_parser(name, help=text)
        p.set_defaults(func=func)
        p.add_argument("--run", required=True, help="the run folder")
        return p

    p = command("plan", cmd_plan, "write units.json")
    p.add_argument("--map", required=True, help="the module map, docs/modules.md of the worktree")
    p.add_argument("--repo", required=True, help="a checkout of the reviewed commit")
    p.add_argument("--wave", required=True, choices=["pilot", "c1", "c2", "c3", "modules"])
    p.add_argument("--module", nargs="+", action="extend", default=[], metavar="NAME",
                   help="a module name, or its path when the name is not unique")
    p.add_argument("--architecture", action="store_true",
                   help="also an architecture unit over the named modules")
    p.add_argument("--limit", type=int, default=6000, help="lines of code in a unit")
    command("status", cmd_status, "list missing and invalid results")
    p = command("check", cmd_check, "validate one result file")
    p.add_argument("file")
    p = command("fail", cmd_fail, "give up one role of a unit")
    p.add_argument("unit")
    p.add_argument("role")
    p.add_argument("--reason", required=True)
    p = command("coverage", cmd_coverage, "read the output of go test -cover")
    p.add_argument("log")

    args = parser.parse_args()
    os.umask(0o077)  # a run holds private findings
    try:
        return args.func(args) or 0
    except (Problem, OSError) as e:
        print("run.py: %s" % e, file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
