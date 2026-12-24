"""Show that doc-api-check.py fails on the mistakes it exists to catch."""
import importlib.util
from pathlib import Path
import tempfile
import unittest

CHECKER = Path(__file__).with_name("doc-api-check.py")
spec = importlib.util.spec_from_file_location("doc_api_check", CHECKER)
tool = importlib.util.module_from_spec(spec)
spec.loader.exec_module(tool)


class DocAPITests(unittest.TestCase):
    """The mutations are applied to the real documents and the real API."""

    @classmethod
    def setUpClass(cls):
        cls.docs = {p: (tool.ROOT / p).read_text(encoding="utf-8") for p in tool.documents(tool.ROOT)}
        cls.internal = tool.internal_identifiers(tool.ROOT)
        cls.extra = ["func ExplainFeatures(requested uint64, supported uint64) FeatureExplanation",
                     "type Backend interface {\n\tReadAt(p []byte, off int32) (int, error)\n}\n"]
        with tempfile.TemporaryDirectory(prefix="ublk-doc-api-test-") as temporary:
            temporary = Path(temporary)
            helper = tool.build_helper(temporary)
            snippets = tool.snippets_of(cls.docs)
            snippets += [s for s in cls.extra if s not in snippets]
            head = tool.read_api(helper, tool.ROOT, snippets)
            baseline = temporary / "baseline"
            baseline.mkdir()
            tool.baseline_source(baseline)
            cls.base = tool.read_api(helper, baseline)["api"]
        cls.api = head["api"]
        cls.decls = dict(zip(snippets, head["decls"]))

    def problems(self, path=None, old=None, new=None, append=None):
        docs = dict(self.docs)
        if old is not None:
            self.assertIn(old, docs[path])
            docs[path] = docs[path].replace(old, new)
        if append is not None:
            docs[path] += append
        return tool.check(self.api, self.base, docs, lambda s: self.decls.get(s) or [],
                          *self.internal).problems

    def assert_fails(self, diagnostic, **mutation):
        problems = self.problems(**mutation)
        self.assertTrue(any(diagnostic in p for p in problems), problems)

    def test_the_documentation_passes(self):
        self.assertEqual(self.problems(), [])

    def test_renamed_mention(self):
        self.assert_fails("ublk has no exported name CreateAndServeNow",
                          path="README.md", old="ublk.CreateAndServe(", new="ublk.CreateAndServeNow(")

    def test_renamed_member_in_a_span(self):
        self.assert_fails("Device has no field or method Grow",
                          path=tool.API_PAGE, append="\nCall `Device.Grow` first.\n")

    def test_member_of_a_type_that_does_not_exist(self):
        for span, owner in (("`DeviceParam.Inline`", "DeviceParam"), ("`Devices.CloseNow()`", "Devices")):
            with self.subTest(span=span):
                self.assert_fails(f"ublk has no type {owner}", path=tool.API_PAGE, append=f"\n{span}\n")

    def test_changed_signature(self):
        self.assert_fails("ExplainFeatures is func", path=tool.API_PAGE,
                          append="\n`" + self.extra[0] + "`\n")

    def test_changed_interface_method(self):
        self.assert_fails("method Backend.ReadAt is", path=tool.API_PAGE,
                          append="\n```go\n" + self.extra[1] + "```\n")

    def test_changed_field_type(self):
        self.assert_fails("field FeatureExplanation.Missing is uint64", path=tool.API_PAGE,
                          old="`Missing uint64`", new="`Missing uint32`")

    def test_added_export_missing_from_the_api_page(self):
        self.assert_fails("DispatchPool was added since v0.3.0", path=tool.API_PAGE,
                          old="DispatchPool", new="the pool")

    def test_added_method_missing_from_the_api_page(self):
        self.assert_fails("MetricsObserver.NonBlocking was added", path=tool.API_PAGE,
                          old="`MetricsObserver.NonBlocking`", new="the metrics observer")

    def test_wrong_argument_count(self):
        self.assert_fails("Recover does not take 2 arguments",
                          path=tool.API_PAGE, append="\n`Recover(ctx, id)`\n")

    def test_release_history_is_not_judged(self):
        path = "site/content/go-ublk/releases.md"
        self.assertEqual(self.problems(path=path, append="\n`ublk.GoneLongAgo`\n"), [])
        self.assert_fails("GoneLongAgo", path=path, old="## Versioning",
                          new="## Versioning\n\n`ublk.GoneLongAgo`")


class FlagTests(unittest.TestCase):
    """The mutations are applied to the real documents and the real programs."""

    @classmethod
    def setUpClass(cls):
        cls.docs = {p: (tool.ROOT / p).read_text(encoding="utf-8") for p in tool.documents(tool.ROOT)}
        cls.units = {p: (tool.ROOT / p).read_text(encoding="utf-8") for p in tool.unit_files(tool.ROOT)}
        with tempfile.TemporaryDirectory(prefix="ublk-doc-flag-test-") as temporary:
            cls.flags = tool.read_flags(Path(temporary))

    def problems(self, path="README.md", append="", units=None):
        docs = dict(self.docs)
        docs[path] += append
        return tool.check_flags(self.flags, docs, units or self.units).problems

    def assert_fails(self, diagnostic, **mutation):
        problems = self.problems(**mutation)
        self.assertTrue(any(diagnostic in p for p in problems), problems)

    def test_the_documentation_passes(self):
        self.assertEqual(self.problems(), [])

    def test_the_sentence_that_named_a_null_flag(self):
        path = "site/content/go-ublk/releases.md"
        docs = dict(self.docs)
        heading = "## On main, not yet released"
        docs[path] = docs[path].replace(heading, heading + "\n\n- `ublk-mem` has `-inline`, `-null` and "
                                        "dispatch flags, and `ublk-loop` exposes the dispatch options.")
        problems = tool.check_flags(self.flags, docs, self.units).problems
        self.assertEqual(len(problems), 1, problems)
        self.assertIn("ublk-mem has no flag -null", problems[0])

    def test_shell_block(self):
        self.assert_fails("ublk-mem has no flag --nope",
                          append="\n```sh\nsudo ./bin/ublk-mem --size=1G \\\n  --nope  # -comment\n```\n")

    def test_exec_start(self):
        path = "examples/systemd/ublk-loop@.service"
        units = dict(self.units)
        self.assertIn("-recovery\n", units[path])
        units[path] = units[path].replace("%i.img -recovery\n", "%i.img -recover\n")
        self.assert_fails("ublk-loop has no flag -recover", units=units)

    def test_another_programs_flag(self):
        for text in ("`ublk-mem -zero-copy`", "Run `ublk-mem` with\n`-zero-copy`.",
                     "With `-zero-copy`, `ublk-mem` is faster."):
            with self.subTest(text=text):
                self.assert_fails("ublk-mem has no flag -zero-copy", append=f"\n{text}\n")

    def test_flag_that_no_program_has(self):
        self.assert_fails("none of our programs has a flag --purge", append="\nPass `--purge=all`.\n")

    def test_go_test_flags_are_gos(self):
        text = "\n```sh\ngo test ./examples/ublk-loop -run X\n```\n\n`go test ./examples/ublk-mem -race`\n"
        self.assertEqual(self.problems(append=text), [])


if __name__ == "__main__":
    unittest.main()
