"""Let unittest resolve site test paths without replacing the stdlib site module."""
from pathlib import Path
import site

# unittest converts filenames to dotted names after Python has loaded site.
site.__path__ = [str(Path(__file__).resolve().parents[1])]
