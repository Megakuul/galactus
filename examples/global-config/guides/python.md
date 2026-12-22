# Python (projects with a pyproject.toml)

- Layout: `pyproject.toml`, code in `src/<package>/`, tests in `tests/`.
- Dependencies come from nixpkgs: the devShell uses `python3.withPackages (ps: [ ... ])`, the package lists the same names in `dependencies`. Declare them in `pyproject.toml` without upper version bounds. No `pip install`, no virtualenv with packages installed by hand.
- A dependency missing from nixpkgs: ask the owner before packaging it yourself or switching the project to uv with uv2nix.
- devShell: the Python environment above plus `ruff`, `pyright` (or `mypy` if the project uses it) and `pytest` in the environment.
- Commands, all must pass:
  - `ruff format --check .`
  - `ruff check .`
  - `pyright` (or `mypy src`)
  - `pytest`
- Package: `python3Packages.buildPythonApplication` (a library: `buildPythonPackage`) with `pyproject = true`, `build-system = [ python3Packages.hatchling ]`, `nativeCheckInputs = [ python3Packages.pytestCheckHook ]` so tests run in the build.
- Type hints on every public function. `pathlib` for paths, `subprocess.run([...], check=True)` without `shell=True`.
- Python version: nixpkgs' default `python3` unless the project pins another.
