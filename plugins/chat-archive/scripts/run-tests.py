"""Run the complete Python suite and fail when required gates disappear."""
from pathlib import Path
import unittest


def main():
    directory = Path(__file__).resolve().parent / "tests"
    for filename in ("test_release.py", "test_reload_wait.py", "test_acceptance.py"):
        if not (directory / filename).is_file():
            raise SystemExit(f"missing required test module {filename}")
    suite = unittest.defaultTestLoader.discover(str(directory))
    if not suite.countTestCases():
        raise SystemExit("no Python tests discovered")
    result = unittest.TextTestRunner(verbosity=2).run(suite)
    if not result.wasSuccessful():
        raise SystemExit(1)


if __name__ == "__main__":
    main()
