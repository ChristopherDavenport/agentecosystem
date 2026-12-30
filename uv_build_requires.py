# Brings into uv's cache, as wheels, what the build of each project here asks for, so
# that uv sync can install the project offline. uv alone brings that only by building.
# One that cannot be brought is told and fails no fetch.
#
# It runs in a fetch, which has the network and a cache to write, so no code of the
# project or of a package may run: before uv sync makes an environment, under -I -S, and
# with uv given this python and no directory of the project. A fetch's command holds no
# brace, hence dict().
import glob, os, subprocess, sys

for name in glob.glob("**/pyproject.toml", recursive=True):
    try:
        import tomllib

        with open(name, "rb") as f:
            build = tomllib.load(f).get("build-system", dict())
        needs = build.get("requires", ["setuptools"])
        # hatchling asks for editables only as it builds an editable install, which is
        # what uv sync makes of the project.
        if any(n.startswith("hatchling") for n in needs):
            needs = needs + ["editables"]
        target = os.path.join("/tmp/build-requires", name)
        subprocess.run(["uv", "pip", "install", "--no-build", "--no-config", "--python", sys.executable, "--target", target, "--", *needs], cwd="/")
    except Exception as e:
        print(name, e)
