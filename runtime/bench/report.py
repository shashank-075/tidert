"""Turns the suite's results into REPORT.md: the machine, the versions, and
for each scenario and storage the median of the runs, side by side.

    python3 bench/report.py all.jsonl > REPORT.md
"""

import json
import os
import platform
import statistics
import subprocess
import sys
from collections import defaultdict

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))

SCENARIOS = {
    "overhead": "The model answers at once: what the runtime itself costs per turn.",
    "model": "Each model call takes 1 s, like a real model: how many conversations the runtime carries at once.",
    "long": "60 turns per conversation: whether a turn gets slower as the conversation grows.",
}


def sh(*cmd):
    try:
        return subprocess.run(cmd, capture_output=True, text=True, timeout=10).stdout.strip()
    except Exception:
        return ""


def machine():
    cpu = ""
    for line in open("/proc/cpuinfo", encoding="utf-8"):
        if line.startswith("model name"):
            cpu = line.split(":", 1)[1].strip()
            break
    mem = ""
    for line in open("/proc/meminfo", encoding="utf-8"):
        if line.startswith("MemTotal"):
            mem = "%.0f GB" % (int(line.split()[1]) / 1024 / 1024)
            break
    pins = [l.strip() for l in open(os.path.join(ROOT, "bench/langgraph/requirements.txt"), encoding="utf-8") if l.startswith(("langgraph==", "langchain-openai=="))]
    return [
        ("CPU", "%s, %d cores" % (cpu, os.cpu_count())),
        ("Memory", mem),
        ("OS", "%s %s" % (platform.system(), platform.release())),
        ("TideRT", sh("git", "-C", ROOT, "describe", "--tags", "--always", "--dirty")),
        ("Go", sh("go", "-C", ROOT, "env", "GOVERSION")),
        ("Python", platform.python_version()),
        ("LangGraph", ", ".join(pins)),
    ]


def median(rows, key):
    vals = [r[key] for r in rows if r.get(key) is not None]
    return statistics.median(vals) if vals else 0.0


def main(path):
    rows = [json.loads(l) for l in open(path, encoding="utf-8") if l.strip()]
    groups = defaultdict(list)
    for r in rows:
        groups[(r["scenario"], r["backend"], r["concurrency"], r["target"])].append(r)

    out = ["# TideRT and LangGraph: the same agent, the same model", ""]
    out += ["| | |", "|---|---|"] + ["| %s | %s |" % kv for kv in machine()] + [""]
    out += [
        "Each turn is a model call that asks for a tool, one HTTP tool call, and a model call that answers, "
        "against the same mock model. Figures are the median of %d runs. Memory and CPU are the runtime's "
        "own processes; the database server is not counted on either side." % max(r["run"] for r in rows),
        "",
    ]
    for scenario, text in SCENARIOS.items():
        backends = sorted({b for (s, b, _, _) in groups if s == scenario})
        if not backends:
            continue
        out += ["## " + scenario, "", text, ""]
        for backend in backends:
            out += ["### " + backend, ""]
            out += [
                "| Concurrent conversations | Turns/s TideRT | Turns/s LangGraph | × | p99 TideRT | p99 LangGraph | Peak memory TideRT | Peak memory LangGraph | CPU per turn TideRT | CPU per turn LangGraph | Errors |",
                "|---|---|---|---|---|---|---|---|---|---|---|",
            ]
            levels = sorted({c for (s, b, c, _) in groups if s == scenario and b == backend})
            for c in levels:
                t = groups.get((scenario, backend, c, "tide"), [])
                l = groups.get((scenario, backend, c, "langgraph"), [])
                tt, lt = median(t, "turns_per_s"), median(l, "turns_per_s")
                ratio = "%.1f" % (tt / lt) if tt and lt else "-"
                errors = sum(r["errors"] for r in t + l)
                out.append(
                    "| %d | %.0f | %.0f | %s | %.0f ms | %.0f ms | %.0f MB | %.0f MB | %.2f ms | %.2f ms | %d |"
                    % (c, tt, lt, ratio, median(t, "p99_ms"), median(l, "p99_ms"), median(t, "peak_rss_mb"), median(l, "peak_rss_mb"),
                       median(t, "cpu_ms_per_turn"), median(l, "cpu_ms_per_turn"), errors)
                )
            out.append("")
    out += ["Reproduce: `bench/suite.sh` (see bench/README.md). Raw results: `all.jsonl`.", ""]
    print("\n".join(out))


if __name__ == "__main__":
    main(sys.argv[1])
