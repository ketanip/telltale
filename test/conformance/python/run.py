"""Launcher: sets the scenario on the capture server, then runs it.

The scenarios module is compiled under the fake path /app/scenarios.py so stack
frames in captured events contain no machine-specific paths.
"""
import sys
import urllib.parse
import urllib.request

port, name = sys.argv[1], sys.argv[2]
sys.argv = ["app.py"]  # keep run-specific values out of the captured event
src = open(__file__.replace("run.py", "scenarios.py")).read()
ns = {"__name__": "scenarios"}
exec(compile(src, "/app/scenarios.py", "exec"), ns)
if name == "--list":
    print("\n".join(ns["SCENARIOS"]))
    sys.exit(0)
q = urllib.parse.urlencode({"sdk": "python", "name": name})
urllib.request.urlopen(urllib.request.Request(f"http://127.0.0.1:{port}/__scenario?{q}", method="POST"))
ns["SCENARIOS"][name](port)
