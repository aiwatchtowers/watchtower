"""Tests for .claude/skills/module-review/run.py; run by test-module-review.sh."""
import importlib.util
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
SKILL = os.path.join(HERE, "..", "..", ".claude", "skills", "module-review")
RUN_PY = os.path.join(SKILL, "run.py")
VIEWS = "WatchtowerDesktop/Sources/Views/"

HEADER = (
    "| Module | Level | Data | Effects | What it does | Worst mistake | Protected by |\n"
    "|---|---|---|---|---|---|---|\n"
)
# No GIT_* of a surrounding hook, no user or system git config.
ENV = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
ENV.update(GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1")
GIT = [
    "git", "-c", "gc.auto=0", "-c", "maintenance.auto=false",
    "-c", "user.name=Test", "-c", "user.email=test@example.com",
    "-c", "commit.gpgsign=false", "-c", "init.defaultBranch=main",
]


def table(heading, *rows):
    """A map table; each row is (name, level)."""
    lines = "".join(
        "| `%s` (2) | %s | S | WX | Does it | Loses it | - |\n" % row for row in rows
    )
    return "#### %s\n\n%s%s\n" % (heading, HEADER, lines)


def business(*parts):
    """The "Business parts" of a map; each part is (name, where, Go line, Swift line),
    and may end with the text of its "Other" line."""
    rows = "".join("| [%s](#x) | C1 | Why | %s |\n" % p[:2] for p in parts)
    sections = "".join(
        "### %s\n\n| Submodule | Level |\n|---|---|\n| x | C1 |\n\n"
        "- **Go:** %s\n%s- **Swift and others:** %s\n\n"
        % (name, go, "".join("- **Other:** %s\n" % o for o in other), swift)
        for name, _, go, swift, *other in parts)
    return ("## Business parts\n\n| Part | Level | Why it exists | Where |\n|---|---|---|---|\n"
            + rows + "\n" + sections + "## Code modules\n\n")


def go_file(package, lines):
    return "package %s\n" % package + "// filler\n" * (lines - 1)


class ModuleReviewTest(unittest.TestCase):
    def setUp(self):
        self.tmp = os.path.realpath(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.tmp)
        self.repo = os.path.join(self.tmp, "repo")
        self.map = os.path.join(self.tmp, "modules.md")
        self.run_dir = os.path.join(self.tmp, "run")
        os.mkdir(self.repo)

    # Helpers

    def write(self, path, text):
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, "w", encoding="utf-8") as f:
            f.write(text)

    def git(self, *args):
        return subprocess.run(
            GIT + list(args), cwd=self.repo, env=ENV, check=True,
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, universal_newlines=True,
        ).stdout.strip()

    def setup_repo(self, map_text, files):
        self.write(self.map, "# Map\n\n" + map_text)
        for path, text in files.items():
            self.write(os.path.join(self.repo, path), text)
        self.git("init", "-q")
        self.git("add", "-A")
        self.git("commit", "-q", "-m", "x")

    def run_py(self, *args, code=0):
        p = subprocess.run(
            [sys.executable, RUN_PY] + list(args), env=ENV,
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, universal_newlines=True,
        )
        self.assertNotIn("Traceback", p.stderr)
        self.assertEqual(p.returncode, code, p.stdout + p.stderr)
        return p

    def plan(self, wave, *args, code=0):
        p = self.run_py("plan", "--map", self.map, "--repo", self.repo,
                        "--run", self.run_dir, "--wave", wave, *args, code=code)
        return self.units() if code == 0 else p

    def replan(self, wave, *args):
        shutil.rmtree(self.run_dir, ignore_errors=True)
        return self.plan(wave, *args)

    def units(self):
        with open(os.path.join(self.run_dir, "units.json"), encoding="utf-8") as f:
            return json.load(f)

    def status(self):
        return self.run_py("status", "--run", self.run_dir).stdout.splitlines()

    def check(self, path, code=0):
        return self.run_py("check", "--run", self.run_dir, path, code=code).stdout

    def one_module(self, level="C1"):
        """A run with one unit over internal/a/a.go (3 lines); returns its id."""
        self.setup_repo(table("Alpha: Go", ("a", level)), {"internal/a/a.go": go_file("a", 3)})
        return self.plan(level.lower())["units"][0]["id"]

    def finding(self, fid, **fields):
        f = {
            "id": fid, "check": "bug", "severity": "High", "location": "internal/a/a.go:1",
            "claim": "c", "scenario": "s", "evidence": "e", "fix": "f", "test": "t", "known": "",
        }
        f.update(fields)
        return f

    def raw(self, unit, role, findings=(), /, **fields):
        path = os.path.join(self.run_dir, "raw", "%s.%s.json" % (unit, role))
        data = {
            "commit": self.units()["commit"], "unit": unit, "role": role,
            "findings": list(findings), "not_reviewed": [],
            "tests_seen": [{"module": self.units()["units"][0]["modules"][0]["path"],
                            "case": "worst mistake", "test": ""}],
        }
        data.update(fields)
        self.write(path, json.dumps(data))
        return path

    def verdicts(self, unit, /, *ids, **fields):
        path = os.path.join(self.run_dir, "verdicts", unit + ".json")
        verdicts = []
        for i in ids:
            v = {"id": i, "verdict": "confirmed", "reason": "r", "location": "internal/a/a.go:2"}
            v.update(fields)
            verdicts.append(v)
        self.write(path, json.dumps(
            {"commit": self.units()["commit"], "unit": unit, "verdicts": verdicts}))
        return path

    # plan

    def test_levels_and_roles(self):
        self.setup_repo(
            table("Alpha: Go", ("a", "C1"), ("b", "C2"), ("c", "C3"), ("d", "C4")),
            dict({"internal/%s/x.go" % m: go_file(m, 2) for m in "abcd"},
                 **{"go.mod": "module example\n"}),
        )
        for wave, name, roles in (
            ("c1", "a", ["danger", "truth"]), ("c2", "b", ["full"]), ("c3", "c", ["light"]),
        ):
            got = self.replan(wave)
            unit = got["units"][0]
            self.assertEqual([u["id"] for u in got["units"]],
                             ["%s-%s" % (wave, name)] + ["architecture"] * (wave == "c2"))
            self.assertEqual(unit["roles"], roles)
            self.assertEqual(unit["level"], wave.upper())
            self.assertEqual(unit["group"], "Alpha: Go")
            self.assertEqual(unit["modules"], [{
                "name": name, "path": "internal/" + name, "data": "S", "effects": "WX",
                "worst": "Loses it", "protected": "",
            }])
            self.assertEqual([m["name"] for m in got["unread"]], ["d"] if wave == "c3" else [])
            self.assertEqual(got["wave"], wave)
            self.assertEqual(got["repo"], self.repo)
            self.assertEqual(got["commit"], self.git("rev-parse", "HEAD"))

    def test_split_by_limit(self):
        files = {"internal/a/%s.go" % n: go_file("a", 6) for n in "xyz"}
        self.setup_repo(table("Alpha: Go", ("a", "C1")), files)
        units = self.plan("c1", "--limit", "10")["units"]
        self.assertEqual([u["files"] for u in units], [[f] for f in sorted(files)])
        self.assertEqual([u["lines"] for u in units], [6, 6, 6])
        self.assertEqual(len({u["id"] for u in units}), 3)
        # A file over the limit is a unit of its own, not an error.
        units = self.replan("c1", "--limit", "5")["units"]
        self.assertEqual([u["files"] for u in units], [[f] for f in sorted(files)])

    def test_pack_small(self):
        files = {"internal/%s/x.go" % m: go_file(m, 3) for m in "abc"}
        self.setup_repo(table("Alpha: Go", ("b", "C3"), ("a", "C3"))
                        + table("Beta: Go", ("c", "C3")), files)
        units = self.plan("c3")["units"]
        self.assertEqual([[m["name"] for m in u["modules"]] for u in units], [["b", "a"], ["c"]])
        self.assertEqual(units[0]["files"], ["internal/b/x.go", "internal/a/x.go"])
        self.assertEqual([u["lines"] for u in units], [6, 3])
        self.assertEqual(len(self.replan("c3", "--limit", "5")["units"]), 3)

    def test_longest_prefix(self):
        self.setup_repo(table("Alpha: Go", ("a", "C1"), ("a/b", "C2")), {
            "internal/a/y.go": go_file("a", 2), "internal/a/b/x.go": go_file("b", 2),
        })
        self.assertEqual(self.plan("c1")["units"][0]["files"], ["internal/a/y.go"])
        self.assertEqual(self.replan("c2")["units"][0]["files"], ["internal/a/b/x.go"])

    def test_loose_files(self):
        core = "WatchtowerDesktop/Sources/WatchtowerCore/Services/"
        app = "WatchtowerDesktop/Sources/Services/"
        rows = (HEADER + "| `Services` (loose files) | C1 | S | W | x | y | - |\n"
                "| `%s` | C2 | S | W | x | y | - |\n\n")
        self.setup_repo(
            # The row of the whole target must not take the new folder either.
            table("Mac app: targets", ("WatchtowerCore", "C3"))
            + "#### Mac app: WatchtowerCore\n\n" + rows % "Services/Chat"
            + "#### Mac app: services\n\n" + rows % "Connect",
            {core + "x.swift": "\n", core + "Chat/y.swift": "\n",
             app + "x.swift": "\n", app + "Connect/y.swift": "\n",
             core + "New/deep/w.swift": "\n", app + "New/w.swift": "\n"},
        )
        self.assertEqual([u["files"] for u in self.plan("c1")["units"]],
                         [[core + "x.swift"], [app + "x.swift"]])
        got = self.replan("c2")
        self.assertEqual([u["files"] for u in got["units"][:-1]], [
            [core + "Chat/y.swift"], [app + "Connect/y.swift"],
            [app + "New/w.swift", core + "New/deep/w.swift"]])
        self.assertEqual(got["unmapped"], [app + "New", core + "New"])

    def test_loose_package_root(self):
        # The row of a package's project files must not hide a new folder in a base below it.
        rows = (HEADER + "| `WatchtowerDesktop` (loose files) | C1 | - | - | x | y | - |\n"
                "| `WatchtowerChat` (loose files) | C2 | - | - | x | y | - |\n\n")
        self.setup_repo("#### Swift packages: project files\n\n" + rows, {
            "WatchtowerDesktop/Package.swift": "\n", "WatchtowerChat/Package.swift": "\n",
            "WatchtowerDesktop/Sources/NewTarget/v.swift": "\n",
            "WatchtowerDesktop/Sources/Views/NewScreen/v.swift": "\n",
            "WatchtowerChat/New/v.swift": "\n",
        })
        got = self.plan("c1")
        self.assertEqual([u["files"] for u in got["units"]],
                         [["WatchtowerDesktop/Package.swift"]])
        self.assertEqual(got["unmapped"], [
            "WatchtowerChat/New", "WatchtowerDesktop/Sources/NewTarget",
            "WatchtowerDesktop/Sources/Views/NewScreen"])

    def test_project_files(self):
        # Pinned dependencies and app rights: the nearest module has them, also when it is
        # the row of the package's loose files and the file lies deeper.
        phone = "WatchtowerMobile/"
        self.setup_repo(
            "### Top level\n\n| Folder | Level | What it is |\n|---|---|---|\n"
            "| `scripts/` | C1 | Scripts |\n\n"
            + table("iPhone app extensions", ("NotifyService", "C1"))
            + "#### Swift packages: project files\n\n" + HEADER
            + "| `WatchtowerMobile` (loose files) | C1 | - | - | x | y | - |\n\n",
            {phone + "project.yml": "\n", phone + "Phone.entitlements": "\n",
             phone + "Phone.xcodeproj/shared/Package.resolved": "\n",
             phone + "NotifyService/n.swift": "\n",
             phone + "NotifyService/N.entitlements": "\n",
             phone + "New/n.swift": "\n", "scripts/App.entitlements": "\n"})
        got = self.plan("c1")
        self.assertEqual({u["modules"][0]["path"]: u["files"] for u in got["units"]}, {
            "WatchtowerMobile/NotifyService": [phone + "NotifyService/N.entitlements",
                                               phone + "NotifyService/n.swift"],
            "WatchtowerMobile": [phone + "Phone.entitlements",
                                 phone + "Phone.xcodeproj/shared/Package.resolved",
                                 phone + "project.yml"],
            "scripts": ["scripts/App.entitlements"]})
        self.assertEqual(got["unmapped"], ["WatchtowerMobile/New"])
        self.assertEqual(got["not_taken"], {})

    def test_tests_not_counted(self):
        self.setup_repo(
            "### Top level\n\n| Folder | Level | What it is |\n|---|---|---|\n"
            "| `internal/` | C1 | Go |\n| `scripts/` | C1 | Scripts |\n| `docs/` | C3 | Text |\n\n"
            + table("Alpha: Go", ("a", "C1")),
            {
                "internal/a/x.go": go_file("a", 6), "internal/a/x_test.go": go_file("a", 5),
                "internal/a/y.go": go_file("a", 6), "internal/a/sub/z.go": go_file("sub", 6),
                "internal/a/sub/z_test.go": go_file("sub", 5),
                "scripts/s.sh": "a\nb", "scripts/tests/test-s.sh": "a\n", "docs/d.sh": "a\n",
            },
        )
        units = self.plan("c1", "--limit", "7")["units"]
        self.assertEqual([(u["files"], u["tests"], u["lines"]) for u in units], [
            # Go tests go to every unit with a file of their package.
            (["internal/a/sub/z.go"], ["internal/a/sub/z_test.go"], 6),
            (["internal/a/x.go"], ["internal/a/x_test.go"], 6),
            (["internal/a/y.go"], ["internal/a/x_test.go"], 6),
            (["scripts/s.sh"], ["scripts/tests/test-s.sh"], 2),
        ])

    def test_unmapped(self):
        self.setup_repo(table("Alpha: Go", ("a", "C1")), {
            "internal/a/a.go": go_file("a", 2), "internal/newpkg/x.go": go_file("newpkg", 2),
            "internal/newpkg/sub/y.go": go_file("sub", 2),
            "internal/newpkg/a_test.go": go_file("newpkg", 2),
            # A stray file beside a base must not swallow a new folder below it.
            "WatchtowerDesktop/Package.swift": "\n",
            "WatchtowerDesktop/Sources/Views/Loose.swift": "\n",
            "WatchtowerDesktop/Sources/Views/NewScreen/v.swift": "\n",
        })
        got = self.plan("c2")
        views = "WatchtowerDesktop/Sources/Views"
        self.assertEqual(got["unmapped"],
                         ["WatchtowerDesktop", views, views + "/NewScreen", "newpkg"])
        got = self.replan("modules", "--module", "newpkg")
        self.assertEqual(len(got["units"]), 1)
        self.assertEqual(got["units"][0]["roles"], ["full"])
        self.assertEqual(got["units"][0]["files"],
                         ["internal/newpkg/sub/y.go", "internal/newpkg/x.go"])
        self.assertEqual(got["units"][0]["tests"], ["internal/newpkg/a_test.go"])

    def test_unmapped_tests_only(self):
        self.setup_repo(table("Alpha: Go", ("a", "C1")), {
            "internal/a/a.go": go_file("a", 2), "internal/guard/g_test.go": go_file("guard", 2)})
        got = self.plan("c2")
        self.assertEqual(got["unmapped"], ["guard"])
        self.assertEqual(got["empty"], [{"path": "internal/guard", "level": "C2"}])
        self.assertEqual(got["go_packages"], ["internal/guard"])
        self.assertEqual([u["id"] for u in got["units"]], ["architecture"])

    def test_empty_module(self):
        self.setup_repo(table("Alpha: Go", ("a", "C1"), ("a/b", "C2"), ("d", "C4")), {
            "go.mod": "module example\n",
            "internal/a/b/b.go": go_file("b", 2), "internal/d/README.md": "x\n"})
        got = self.plan("c1")
        self.assertEqual(got["empty"], [{"path": "internal/a", "level": "C1"}])
        self.assertEqual((got["units"], got["missing"]), ([], []))
        self.assertEqual(self.replan("c3")["empty"], [])

    def test_sql_and_not_taken(self):
        self.setup_repo(table("Alpha: Go", ("a", "C1")), {
            "internal/a/a.go": go_file("a", 2), "internal/a/migrations/1.sql": "a\nb\nc\n",
            "internal/a/testdata/old.sql": "a\n", "internal/a/testdata/gen.go": "package x\n",
            "internal/a/p.tmpl": "x", "internal/a/q.tmpl": "x", "Makefile": "x",
            "docs/x.md": "x", "WatchtowerDesktop/Tests/T.swift": "x",
            "WatchtowerDesktop/Tests/U.swift": "x",
        })
        out = self.run_py("plan", "--map", self.map, "--repo", self.repo,
                          "--run", self.run_dir, "--wave", "c1").stdout.splitlines()
        got = self.units()
        self.assertEqual([(u["files"], u["lines"]) for u in got["units"]],
                         [(["internal/a/a.go", "internal/a/migrations/1.sql"], 5)])
        self.assertEqual(got["not_taken"], {".tmpl": 2, "Swift tests": 2, "Makefile": 1})
        for line in ("not taken: 2 .tmpl", "not taken: 2 Swift tests", "not taken: 1 Makefile"):
            self.assertIn(line, out)

    def test_phone_extensions(self):
        phone = "WatchtowerMobile/"
        self.setup_repo(
            table("iPhone app", ("App", "C1")) + table("iPhone app extensions", ("NotifyService", "C1")),
            {phone + "Sources/App/a.swift": "\n", phone + "NotifyService/n.swift": "\n",
             phone + "Widget/w.swift": "\n", phone + "project.yml": "\n"})
        got = self.plan("c1")
        self.assertEqual([u["files"] for u in got["units"]],
                         [[phone + "Sources/App/a.swift"], [phone + "NotifyService/n.swift"]])
        self.assertEqual(got["unmapped"], ["WatchtowerMobile/Widget", "WatchtowerMobile"])

    def test_missing_folder(self):
        self.setup_repo(table("Alpha: Go", ("a", "C1"), ("gone", "C1")),
                        {"internal/a/a.go": go_file("a", 2)})
        got = self.plan("c1")
        self.assertEqual(got["missing"], ["gone"])
        self.assertEqual([m["name"] for u in got["units"] for m in u["modules"]], ["a"])

    def test_unknown_heading(self):
        self.setup_repo(table("Mac app: gadgets", ("a", "C1")), {"internal/a/a.go": "package a\n"})
        self.assertIn("Mac app: gadgets", self.plan("c1", code=1).stderr)
        self.assertFalse(os.path.exists(os.path.join(self.run_dir, "units.json")))

    def test_plan_refuses_replace(self):
        self.one_module()
        path = os.path.join(self.run_dir, "units.json")
        with open(path, "rb") as f:
            before = f.read()
        self.assertIn("already exists", self.plan("c2", code=1).stderr)
        with open(path, "rb") as f:
            self.assertEqual(f.read(), before)
        self.assertEqual(sorted(os.listdir(self.run_dir)), ["units", "units.json"])

    def test_plan_changed_worktree(self):
        self.setup_repo(table("Alpha: Go", ("a", "C1")), {"internal/a/a.go": go_file("a", 2)})
        self.write(os.path.join(self.repo, "internal/a/a.go"), go_file("a", 3))
        for staged in (False, True):
            if staged:
                self.git("add", "-A")
            self.assertIn("changed files", self.plan("c1", code=1).stderr)
            self.assertFalse(os.path.exists(self.run_dir))
        self.git("commit", "-q", "-m", "y")
        self.write(os.path.join(self.repo, "untracked.txt"), "x\n")
        self.assertEqual(len(self.plan("c1")["units"]), 1)

    def test_modules_wave(self):
        self.setup_repo(table("Alpha: Go", ("a", "C1"), ("b", "C1"), ("chat", "C1"))
                        + table("Mac app: screens", ("chat", "C2")), {
            "internal/a/a.go": go_file("a", 2), "internal/b/b.go": go_file("b", 2),
            "internal/chat/c.go": go_file("chat", 2),
            "WatchtowerDesktop/Sources/Views/chat/c.swift": "\n",
        })
        got = self.plan("modules", "--module", "a")
        self.assertEqual([u["files"] for u in got["units"]], [["internal/a/a.go"]])
        shutil.rmtree(self.run_dir)
        self.assertIn("nosuch", self.plan("modules", "--module", "nosuch", code=1).stderr)
        # One name in two tables: the error lists the paths, and a path selects.
        self.assertIn("internal/chat", self.plan("modules", "--module", "chat", code=1).stderr)
        got = self.plan("modules", "--module", "internal/chat")
        self.assertEqual([u["files"] for u in got["units"]], [["internal/chat/c.go"]])

    def test_unread_importers(self):
        views = "WatchtowerDesktop/Sources/Views/"
        self.setup_repo(
            table("Alpha: Go", ("a", "C1"), ("used", "C4"), ("unused", "C4"))
            + table("Mac app: screens", ("Shared", "C4"), ("Bare", "C4"), ("Home", "C1")),
            {
                "go.mod": "module example\n",
                "internal/used/u.go": "package used\n",
                "internal/unused/u.go": "package unused\n",
                "internal/a/a.go": 'package a\n\nimport (\n\t"fmt"\n\n\tx "example/internal/used"\n)\n',
                "internal/a/b.go": 'package a\n\nimport "example/internal/used"\n',
                "internal/a/a_test.go": 'package a\n\nimport "example/internal/unused"\n',
                views + "Shared/s.swift": "public struct PanelRow {\n    enum Kind { case a }\n}\n",
                views + "Shared/t.swift": "let r = PanelRow()\n",
                views + "Bare/b.swift": "extension String {}\n",
                views + "Home/h.swift": "let r = PanelRow()\n",
                views + "Home/i.swift": "// PanelRow\nlet k = Kind.a\n",
                "WatchtowerDesktop/Tests/T.swift": "let r = PanelRow()\n",
            },
        )
        got = self.plan("c3")
        self.assertEqual(got["units"], [])
        self.assertEqual({u["name"]: u["importers"] for u in got["unread"]},
                         {"used": 1, "unused": 0, "Shared": 1, "Bare": None})
        self.assertEqual(got["unread"][0]["path"], "internal/used")

    def test_modules_c4(self):
        self.setup_repo(table("Alpha: Go", ("a", "C1"), ("d", "C4")), {
            "go.mod": "module example\n",
            "internal/a/a.go": go_file("a", 2), "internal/d/d.go": go_file("d", 2)})
        got = self.plan("modules", "--module", "d")
        self.assertEqual(got["units"], [])
        self.assertEqual(got["unread"], [{"name": "d", "path": "internal/d", "importers": 0}])
        self.assertEqual(self.status(), ["done 0 of 0"])

    def cross(self, got):
        """The ids of the units that are not a module's own."""
        return [u["id"] for u in got["units"] if not re.match(r"c[123]-", u["id"])]

    def test_cross_units(self):
        self.setup_repo(
            business(
                ("Daily work", "Mac; Inbox also on iPhone", "`a`, `gone`",
                 "Views/Home, Inbox (cards), Lost; WatchtowerMobile"),
                ("Only screens", "Mac", "none of its own.", "Views/Usage; Chat/Deep; tool"),
                ("Low", "Mac", "`d`", "Views/Bare"))
            + table("Alpha: Go", ("a", "C1"), ("b", "C1"), ("d", "C4"), ("gone", "C1"))
            + table("Mac app: screens", ("Home", "C2"), ("Inbox", "C1"), ("Usage", "C2"),
                    ("Bare", "C4"))
            + table("iPhone app", ("Features/Inbox", "C1")),
            {
                "go.mod": "module example\n",
                "internal/a/a.go": go_file("a", 2), "internal/b/b.go": go_file("b", 2),
                "internal/d/d.go": go_file("d", 2),
                VIEWS + "Home/h.swift": "\n", VIEWS + "Inbox/i.swift": "\n",
                VIEWS + "Usage/u.swift": "\n", VIEWS + "Bare/b.swift": "\n",
                "WatchtowerDesktop/Sources/WatchtowerCore/Chat/Deep/c.swift": "\n",
                "WatchtowerMobile/Sources/Features/Inbox/i.swift": "\n", "tool/t.sh": "\n",
            })
        got = self.plan("c1")
        jobs = ["go-swift", "mac-iphone", "writers"]
        self.assertEqual(self.cross(got), ["ui-inbox", "ui-iphone-inbox"]
                         + ["seam-daily-work-" + j for j in jobs])
        seams = [u for u in got["units"] if u["roles"] == ["seam"]]
        self.assertEqual([u["group"] for u in seams], jobs)
        for u in seams:
            self.assertEqual([m["path"] for m in u["modules"]],
                             ["internal/a", VIEWS + "Home", VIEWS + "Inbox", "WatchtowerMobile"])
            self.assertEqual((u["files"], u["tests"], u["lines"]), ([], [], 0))
            self.assertEqual(u["modules"][0]["worst"], "Loses it")
        # The module table names `gone` already; the part's line adds only the screen.
        self.assertEqual(got["missing"], ["gone", "Views/Lost"])
        ui = got["units"][[u["id"] for u in got["units"]].index("ui-inbox")]
        self.assertEqual((ui["roles"], ui["level"], ui["files"]),
                         (["ui"], "C1", [VIEWS + "Inbox/i.swift"]))
        with open(os.path.join(self.run_dir, "units", "ui-inbox.json"), encoding="utf-8") as f:
            self.assertEqual(json.load(f), dict(ui, commit=got["commit"]))

        # No iPhone, no Go: only the writers. The whole code base ends the wave.
        got = self.replan("c2")
        # Home is C2, but its part was done with its C1 module.
        self.assertEqual(self.cross(got), ["ui-home", "ui-usage", "seam-only-screens-writers",
                                           "architecture"])
        self.assertEqual([m["path"] for u in got["units"] if "only-screens" in u["id"]
                          for m in u["modules"]],
                         [VIEWS + "Usage", "WatchtowerDesktop/Sources/WatchtowerCore/Chat/Deep",
                          "tool"])
        self.assertEqual((got["units"][-1]["id"], got["units"][-1]["modules"]),
                         ("architecture", []))
        self.assertEqual(got["units"][-1]["roles"], ["architecture"])
        self.assertEqual(self.cross(self.replan("c3")), [])

        # Named modules; a C4 module brings neither a screen nor a seam.
        self.assertEqual(self.cross(self.replan("modules", "--module", "b", "d", "Bare")), [])
        self.assertEqual(self.cross(self.replan("modules", "--module", "Usage")),
                         ["ui-usage", "seam-only-screens-writers"])
        got = self.replan("modules", "--module", "b", "d", "--architecture")
        self.assertEqual(self.cross(got), ["architecture"])
        self.assertEqual([m["name"] for m in got["units"][-1]["modules"]], ["b", "d"])
        # An empty list would mean the whole code base.
        self.assertEqual(self.cross(self.replan("modules", "--module", "gone",
                                                "--architecture")), [])
        shutil.rmtree(self.run_dir)
        self.assertIn("--architecture", self.plan("c1", "--architecture", code=1).stderr)

    def test_cross_units_other_line(self):
        # A part of release files only. The documents of the line are no code.
        self.setup_repo(
            "### Top level\n\n| Folder | Level | What it is |\n|---|---|---|\n"
            "| `scripts/` | C1 | Scripts |\n| `.github/` | C1 | CI |\n\n"
            + business(("Distribution", "Mac", "none of its own.", "Views/Usage",
                        "`scripts/install.sh`, `.github/workflows/r.yml`, `docs/legal`, "
                        "`scripts/lost.sh`"))
            + table("Mac app: screens", ("Usage", "C3")),
            {"scripts/install.sh": "\n", "scripts/x.sh": "\n", ".github/workflows/r.yml": "\n",
             "docs/legal/p.md": "\n", VIEWS + "Usage/u.swift": "\n"})
        got = self.plan("c1")
        self.assertEqual(self.cross(got), ["seam-distribution-writers"])
        self.assertEqual([m["path"] for m in got["units"][-1]["modules"]],
                         ["scripts/install.sh", ".github/workflows/r.yml", VIEWS + "Usage"])
        self.assertEqual(got["missing"], ["scripts/lost.sh"])

    def test_cross_units_pilot(self):
        go = ["dbkey", "secretstore", "purge", "ownerconfirm", "workbenchgit"]
        self.setup_repo(
            business(("Sources and connections", "Mac; CLI", "`slack`", "Views/Connections"),
                     ("Privacy, security and control", "Mac; CLI", "`dbkey`, `purge`", "Views/X"),
                     ("AI chat and agent actions", "Mac, iPhone", "`ownerconfirm`", "Views/X"))
            + table("Alpha: Go", ("slack", "C1"), *((n, "C1") for n in go))
            + table("Mac app: screens", ("Connections", "C2"), ("X", "C1")),
            dict({"internal/%s/x.go" % n: go_file(n, 2) for n in go + ["slack"]},
                 **{VIEWS + "Connections/c.swift": "\n", VIEWS + "X/x.swift": "\n"}))
        self.assertEqual(self.cross(self.plan("pilot")), [
            "ui-connections",
            "seam-sources-and-connections-go-swift", "seam-sources-and-connections-writers",
            "seam-privacy-security-and-control-go-swift",
            "seam-privacy-security-and-control-writers"])

    def test_ui_units_split(self):
        self.setup_repo(table("Mac app: screens", ("Inbox", "C1")),
                        {VIEWS + "Inbox/%s.swift" % n: "a\n" * 6 for n in "ab"})
        out = self.run_py("plan", "--map", self.map, "--repo", self.repo, "--run", self.run_dir,
                          "--wave", "c1", "--limit", "10").stdout.splitlines()
        ui = [u for u in self.units()["units"] if u["roles"] == ["ui"]]
        self.assertEqual([(u["id"], u["lines"]) for u in ui], [("ui-inbox", 6), ("ui-inbox-2", 6)])
        self.assertIn("role danger: 2 results, 12 lines", out)
        self.assertIn("role ui: 2 results, 12 lines", out)
        self.assertIn("no business parts in the map: no seam units", out)

    def test_ui_as_code(self):
        """Screen code that only a module unit holds: nobody looks at it as a screen."""
        app, view = "WatchtowerDesktop/Sources/App/", "import Foundation\nimport SwiftUI\n"
        self.setup_repo(
            table("Mac app: targets", ("App", "C1"))
            + table("Mac app: screens", ("Home", "C1"), ("Bare", "C4")),
            {app + "Main.swift": view, app + "Plain.swift": "// import SwiftUI\nimport SwiftUIX\n",
             app + "Late.swift": "@preconcurrency import SwiftUI\n",
             VIEWS + "Home/h.swift": view, VIEWS + "Bare/b.swift": view,
             VIEWS + "Loose.swift": view, "WatchtowerDesktop/Tests/T.swift": view})
        self.assertEqual(self.plan("c1")["ui_as_code"], [app + "Late.swift", app + "Main.swift"])
        self.assertEqual(self.replan("c2")["ui_as_code"], [VIEWS + "Loose.swift"])
        self.assertEqual(self.replan("c3")["ui_as_code"], [])

    def test_parts_unreadable(self):
        text = business(("Daily work", "Mac", "`a`", "Views/Home"))
        for broken in (text.replace("### Daily work", "### Daily job"),
                       text.replace("- **Go:**", "- Go:"),
                       text[:text.index("### Daily")] + "## Code modules\n\n"):
            shutil.rmtree(self.repo)
            self.setup_repo(broken + table("Alpha: Go", ("a", "C1")),
                            {"internal/a/a.go": go_file("a", 2)})
            self.assertIn("Daily", self.plan("c1", code=1).stderr)

    def test_briefs_cover_roles(self):
        """Every role that a plan can hold, and the refuter, has its brief."""
        spec = importlib.util.spec_from_file_location("module_review_run", RUN_PY)
        run = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(run)
        with open(os.path.join(SKILL, "briefs.md"), encoding="utf-8") as f:
            text = f.read()
        briefs = dict(re.findall(r"^## (.+)\n((?:(?!## ).*\n)*)", text, re.M))
        roles = {r for some in run.LEVEL_ROLES.values() for r in some} | set(run.CROSS_ROLES)
        self.assertEqual(roles, {"danger", "truth", "full", "light", "seam", "ui", "architecture"})
        for role in sorted(roles) + ["refuter"]:
            self.assertGreater(len(briefs.get(role, "")), 100, role)
        for place in ("cmd", "internal", "WatchtowerDesktop", "WatchtowerKit", "WatchtowerMobile",
                      "WatchtowerChat", "WatchtowerChatText", "WatchtowerInterface",
                      "internal/db", "internal/hub",
                      "WatchtowerDesktop/Sources/WatchtowerCore/Database",
                      "WatchtowerKit/Sources/WatchtowerSync/Replica"):
            self.assertIn("`%s`" % place, briefs["seam"])
        for part in ("Desktop", "Kit", "Mobile", "Chat", "ChatText", "Interface"):
            tests = "Watchtower%s/Tests" % part
            self.assertIn("`%s`" % tests, briefs["Every role"])
            self.assertTrue(os.path.isdir(os.path.join(SKILL, "..", "..", "..", tests)), tests)
        # The JSON shapes in the briefs are the ones run.py accepts.
        shapes = [json.loads(b) for b in re.findall(r"```json\n(.*?)```", text, re.S)]
        finding = shapes[0]["findings"][0]
        self.assertEqual(set(finding), set(run.FINDING_FIELDS) | {"known"})
        self.assertEqual(set(shapes[0]), {"commit", "unit", "role", "findings", "not_reviewed",
                                          "tests_seen"})
        unit = self.one_module()
        at = {"commit": self.units()["commit"], "unit": unit}
        here = {"location": "internal/a/a.go:1"}
        seen = [dict(t, module=t["module"].replace("internal/x", "internal/a")) for t in shapes[0]["tests_seen"]]
        self.check(self.raw(unit, "danger", **dict(
            shapes[0], **at, findings=[dict(finding, **here)], tests_seen=seen)))
        self.write(os.path.join(self.run_dir, "verdicts", unit + ".json"), json.dumps(dict(
            shapes[1], **at, verdicts=[dict(shapes[1]["verdicts"][0], **here)])))
        self.check(os.path.join(self.run_dir, "verdicts", unit + ".json"))

    # status

    def test_status_truncated(self):
        unit = self.one_module()
        path = self.raw(unit, "danger")
        self.raw(unit, "truth")
        self.assertEqual(self.status(), ["done 2 of 2"])
        with open(path, encoding="utf-8") as f:
            text = f.read()
        self.write(path, text[:len(text) // 2])
        self.assertEqual(self.status(), ["todo %s danger" % unit, "done 1 of 2"])

    def test_empty_findings_valid(self):
        unit = self.one_module()
        for role in ("danger", "truth"):
            self.check(self.raw(unit, role))
        self.assertEqual(self.status(), ["done 2 of 2"])

    def test_status_verdicts(self):
        unit = self.one_module()
        self.raw(unit, "danger", [self.finding("danger-1")])
        self.assertEqual(self.status(), ["todo %s truth" % unit, "done 1 of 2"])
        self.raw(unit, "truth")
        self.assertEqual(self.status(), ["todo %s verdicts" % unit, "done 2 of 3"])
        self.check(self.verdicts(unit, "danger-1"))
        self.assertEqual(self.status(), ["done 3 of 3"])

    def test_failed_role(self):
        unit = self.one_module()
        self.raw(unit, "truth", [self.finding("truth-1")])
        self.run_py("fail", "--run", self.run_dir, unit, "danger", "--reason", "two\nbad files")
        failed = "failed %s danger two bad files" % unit
        self.assertEqual(self.status(), ["todo %s verdicts" % unit, "done 1 of 2", failed])
        self.verdicts(unit, "truth-1")
        self.assertEqual(self.status(), ["done 2 of 2", failed])
        # A valid result wins over the failed file.
        self.raw(unit, "danger")
        self.verdicts(unit, "truth-1")
        self.assertEqual(self.status(), ["done 3 of 3"])
        for args in (("nope", "danger", "--reason", "x"), (unit, "full", "--reason", "x"),
                     (unit, "truth", "--reason", " ")):
            self.run_py("fail", "--run", self.run_dir, *args, code=1)

    def test_failed_verdicts(self):
        unit = self.one_module("C3")
        self.raw(unit, "light", [self.finding("light-1")])
        self.run_py("fail", "--run", self.run_dir, unit, "verdicts", "--reason", "gave up")
        self.assertEqual(self.status(), ["done 1 of 1", "failed %s verdicts gave up" % unit])

    def test_stale_verdicts(self):
        unit = self.one_module("C3")
        raw = self.raw(unit, "light", [self.finding("light-1")])
        path = self.verdicts(unit, "light-1")
        at = os.stat(raw).st_mtime_ns
        os.utime(path, ns=(at, at))
        self.check(path)
        os.utime(path, ns=(at - 1000000, at - 1000000))
        self.assertIn("older than the findings", self.check(path, code=1))
        self.assertEqual(self.status(), ["todo %s verdicts" % unit, "done 1 of 2"])

    def test_pinned_worktree(self):
        unit = self.one_module()
        path = self.raw(unit, "danger")
        source = os.path.join(self.repo, "internal/a/a.go")

        def refused(want):
            for args in (("status",), ("check", path)):
                err = self.run_py(args[0], "--run", self.run_dir, *args[1:], code=1).stderr
                self.assertIn(want, err)
                self.assertIn(self.units()["commit"], err)

        self.write(os.path.join(self.repo, "untracked.txt"), "x\n")
        self.check(path)
        self.write(source, "package a\n")
        refused("changed")
        self.git("commit", "-q", "-a", "-m", "y")
        refused("create it again")
        shutil.rmtree(self.repo)
        refused("create it again")

    # check

    def assert_bad_locations(self, unit, locations):
        for loc in locations:
            self.assertIn("location", self.check(
                self.raw(unit, "danger", [self.finding("danger-1", location=loc)]), code=1), loc)
        self.raw(unit, "danger", [self.finding("danger-1")])
        for loc in locations:
            self.assertIn("location", self.check(
                self.verdicts(unit, "danger-1", location=loc), code=1), loc)

    def test_path_escape(self):
        unit = self.one_module()
        self.write(os.path.join(self.tmp, "x.go"), "package x\n")
        os.symlink(os.path.join(self.tmp, "x.go"), os.path.join(self.repo, "link.go"))
        self.assert_bad_locations(unit, [
            "../x.go:1", "/etc/hosts:1", "link.go:1",
            os.path.join(self.repo, "internal/a/a.go") + ":1"])

    def test_line_out_of_range(self):
        unit = self.one_module()
        self.check(self.raw(unit, "danger", [self.finding("danger-1", location="internal/a/a.go:3")]))
        self.assert_bad_locations(unit, [
            "internal/a/a.go:9999", "internal/a/a.go:4", "internal/a/a.go:0", "internal/a/a.go",
            "internal/a/nope.go:1", "internal/a:1", "a\0b:1"])

    def test_location_surrogate(self):
        unit = self.one_module()
        out = self.check(self.raw(
            unit, "danger", [self.finding("danger-1", location="a\ud800.go:1")]), code=1)
        self.assertIn("not a path inside the repository", out)

    def test_other_commit(self):
        unit = self.one_module()
        self.assertIn("commit", self.check(self.raw(unit, "danger", commit="0" * 40), code=1))
        path = self.verdicts(unit)
        self.check(path)
        self.write(path, json.dumps({"commit": "0" * 40, "unit": unit, "verdicts": []}))
        self.assertIn("commit", self.check(path, code=1))

    def test_verdict_missing(self):
        unit = self.one_module()
        self.raw(unit, "danger", [self.finding("danger-1")])
        self.raw(unit, "truth", [self.finding("truth-1")])
        self.check(self.verdicts(unit, "danger-1", "truth-1"))
        out = self.check(self.verdicts(unit, "danger-1"), code=1)
        self.assertIn("truth-1", out)
        self.assertNotIn("danger-1", out)
        self.check(self.verdicts(unit, "danger-1", "truth-1", "truth-1"), code=1)
        self.check(self.verdicts(unit, "danger-1", "truth-1", "truth-9"), code=1)

    def test_ids(self):
        unit = self.one_module()
        for ids in (["1"], ["truth-1"], ["danger-"], ["danger-1", "danger-1"]):
            out = self.check(self.raw(unit, "danger", [self.finding(i) for i in ids]), code=1)
            self.assertIn(repr(ids[-1]), out)

    def test_unknown_values(self):
        unit = self.one_module()
        out = self.check(self.raw(unit, "danger", [self.finding("danger-1", severity="Huge")]), code=1)
        self.assertIn("Huge", out)
        self.raw(unit, "danger", [self.finding("danger-1")])
        self.assertIn("maybe", self.check(self.verdicts(unit, "danger-1", verdict="maybe"), code=1))
        self.assertIn("nope", self.check(self.raw("nope", "danger"), code=1))
        self.assertIn("nope", self.check(self.verdicts("nope"), code=1))
        self.assertIn("full", self.check(self.raw(unit, "full"), code=1))
        # The content must match the file name.
        self.assertIn("role", self.check(self.raw(unit, "danger", role="truth"), code=1))
        self.check(self.map, code=1)

    def test_required_fields(self):
        unit = self.one_module()
        good = self.finding("danger-1")
        self.check(self.raw(unit, "danger", [good]))  # "known" is empty here
        for name in good:
            if name != "known":
                bad = self.raw(unit, "danger", [self.finding("danger-1", **{name: " "})])
                self.assertIn(name, self.check(bad, code=1))
            without = {k: v for k, v in good.items() if k != name}
            self.assertIn(name, self.check(self.raw(unit, "danger", [without]), code=1))
        for name in ("commit", "unit", "role", "findings", "not_reviewed", "tests_seen"):
            self.assertIn(name, self.check(self.raw(unit, "danger", **{name: None}), code=1))
        self.assertIn("case", self.check(
            self.raw(unit, "danger", tests_seen=[{"case": "", "test": "x"}]), code=1))
        self.raw(unit, "danger", [good])
        for name in ("id", "verdict", "reason", "location"):
            self.assertIn(name, self.check(self.verdicts(unit, "danger-1", **{name: ""}), code=1))

    def test_tests_seen_module(self):
        # A unit can hold several modules; the report counts gaps for each one.
        unit = self.one_module()
        case = {"case": "c", "test": ""}
        for bad in (case, dict(case, module=""), dict(case, module="internal/b"),
                    dict(case, module=["internal/a"])):
            self.assertIn("module", self.check(self.raw(unit, "danger", tests_seen=[bad]), code=1))
        self.check(self.raw(unit, "danger", tests_seen=[dict(case, module="internal/a")]))

    def test_location_not_in_commit(self):
        # A build output is in the worktree, but not in the next one that resume makes.
        self.setup_repo(table("Alpha: Go", ("a", "C1")),
                        {"internal/a/a.go": go_file("a", 3), ".gitignore": "build/\n"})
        unit = self.plan("c1")["units"][0]["id"]
        self.write(os.path.join(self.repo, "build", "out.go"), "package out\n")
        out = self.check(self.raw(
            unit, "danger", [self.finding("danger-1", location="build/out.go:1")]), code=1)
        self.assertIn("not in the commit", out)

    def test_invalid_json(self):
        unit = self.one_module()
        path = self.raw(unit, "danger")
        for text in ("{", "[]", "", "null", '{"findings": 3}', "[" * 100000):
            self.write(path, text)
            self.assertNotEqual(self.check(path, code=1), "")
        with open(path, "wb") as f:
            f.write(b"\xff\xfe\x00")
        self.assertNotEqual(self.check(path, code=1), "")
        self.assertNotEqual(self.check(self.raw(unit, "danger", ["text"]), code=1), "")
        os.remove(path)
        self.assertNotEqual(self.check(path, code=1), "")
        self.write(os.path.join(self.run_dir, "units.json"), "{")
        self.assertIn("units.json", self.run_py("status", "--run", self.run_dir, code=1).stderr)

    def test_known_format(self):
        unit = self.one_module()
        for known in ("open:KEY", "fixed:KEY", ""):
            self.check(self.raw(unit, "danger", [self.finding("danger-1", known=known)]))
        for known in ("KEY", "maybe:KEY", "open:"):
            self.assertIn("known", self.check(
                self.raw(unit, "danger", [self.finding("danger-1", known=known)]), code=1))

    # coverage

    def coverage(self, log):
        path = os.path.join(self.tmp, "cover.log")
        self.write(path, log)
        self.run_py("coverage", "--run", self.run_dir, path)
        with open(os.path.join(self.run_dir, "coverage.json"), encoding="utf-8") as f:
            return json.load(f)

    def test_coverage(self):
        code = "package %s\n\nfunc F() int { return 1 }\n"
        test = 'package %s\n\nimport "testing"\n\nfunc TestF(t *testing.T) {\n\tif F() != %d {\n\t\tt.Fatal()\n\t}\n}\n'
        files = {"go.mod": "module example\n\ngo 1.21\n"}
        for name in ("tested", "failing", "untested", "absent", "low"):
            files["internal/%s/x.go" % name] = code % name
        files["internal/tested/x_test.go"] = test % ("tested", 1)
        files["internal/failing/x_test.go"] = test % ("failing", 2)
        self.setup_repo(table("Alpha: Go", ("tested", "C3"), ("failing", "C3"), ("untested", "C3"),
                              ("absent", "C3"), ("low", "C4")), files)
        self.plan("c3")
        env = dict(ENV, GOTOOLCHAIN="local", GOWORK="off", GOPROXY="off", GOMAXPROCS="4")
        p = subprocess.run(
            ["go", "test", "-trimpath", "-cover"]
            + ["./internal/" + n for n in ("tested", "failing", "untested", "low")],
            cwd=self.repo, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
            universal_newlines=True)
        self.assertEqual(p.returncode, 1, p.stdout)
        self.assertEqual(self.coverage(p.stdout), {
            "internal/tested": {"percent": 100.0},
            "internal/failing": {"percent": None, "reason": "failed"},
            "internal/untested": {"percent": None, "reason": "no test files"},
            "internal/absent": {"percent": None, "reason": "not run"},
            "internal/low": {"percent": None, "reason": "no test files"},
        })

    def test_coverage_lines(self):
        names = ("cached", "empty", "none", "broken")
        self.setup_repo(table("Alpha: Go", *((n, "C1") for n in names)), dict(
            {"internal/%s/x.go" % n: go_file(n, 2) for n in names}, **{"go.mod": "module example\n"}))
        self.plan("c1")
        got = self.coverage(
            "ok  \texample/internal/cached\t(cached)\tcoverage: 81.2% of statements\n"
            "ok  \texample/internal/empty\t0.171s\tcoverage: [no statements]\n"
            "?   \texample/internal/none\t[no test files]\n"
            "coverage: 12.0% of statements\n"
            "FAIL\texample/internal/broken [build failed]\n"
            "ok  \texample/internal/other\t0.1s\tcoverage: 5.0% of statements\nFAIL\n")
        self.assertEqual(got, {
            "internal/cached": {"percent": 81.2},
            "internal/empty": {"percent": None, "reason": "no statements"},
            "internal/none": {"percent": None, "reason": "no test files"},
            "internal/broken": {"percent": None, "reason": "failed"},
        })
        # A log made without -cover is refused, not read as "not run".
        log = os.path.join(self.tmp, "cover.log")
        os.remove(os.path.join(self.run_dir, "coverage.json"))
        # A failing test may print the word itself.
        for printed in ("", "coverage: 12.0% of statements\nFAIL\texample/internal/broken\t0.1s\n"):
            self.write(log, "ok  \texample/internal/cached\t0.1s\n" + printed)
            self.assertIn("-cover", self.run_py(
                "coverage", "--run", self.run_dir, log, code=1).stderr)
            self.assertFalse(os.path.exists(os.path.join(self.run_dir, "coverage.json")))


if __name__ == "__main__":
    unittest.main()
