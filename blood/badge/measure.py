"""Build a throwaway consumer and time release binaries with wait4, on Linux."""
import os
from pathlib import Path
import shutil
from statistics import median
import subprocess
import tempfile

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
ROUNDS = 5
RUNS = {"load": 50, "flat": 250_000, "simple": 250_000, "custom": 250_000}

PROGRAM = r'''
namespace timing

pub fn main() fails { std.sys.IoError, badge.Error, std.Malformed, std.Overflow } {
    provide { std.sys.Host } {
        let args = std.os.args()
        let scenario = args[0]
        let iterations = std.num.parse_u64(args[1])?
        let p = match scenario {
            "custom" => badge.Params { font: .Some("arial-bold"), style: .Some("plastic"), text: .Some("Héllo <&>"), fontsize: .Some("13.75"), bgcolor: .Some("f80") }
            "simple" => badge.Params { style: .Some("flat-square-simple") }
            _ => badge.Params {}
        }
        let out = std.bytes.Bytes.with_capacity(1600)
        let sum: u64 = 0
        let allocs: u64 = 0
        let loads = if scenario == "load" { iterations } else { 1 }
        for _ in 0..loads {
            let fonts: Vec<Vec<u8>> = []
            for name in ["Arial", "Arial_Bold", "Arial_Bold_Italic", "Arial_Italic", "Courier_New", "JetBrainsMono", "Verdana", "Verdana_Bold", "Verdana_Bold_Italic", "Verdana_Italic"] {
                fonts.push(std.sys.Fs.read("assets/fonts/$name.ttf")?)
            }
            let b = badge.Badges.new(move fonts)?
            if scenario == "load" { continue }
            for i in 0..10 { b.render_into(p, i.to_i64() * 10000000000 + 1234567890, mut out)? }
            let before = std.perf.heap_allocs()
            for i in 0..iterations {
                b.render_into(p, i.to_i64() + 123456, mut out)?
                sum += out.len()
            }
            allocs = std.perf.heap_allocs() - before
        }
        let rss = std.perf.peak_rss_bytes() ?? 0
        std.sys.Stdio.write_out("$sum $allocs $rss")?
    }
}
'''


def sample(binary, scenario):
    with tempfile.TemporaryFile() as stream:
        child = subprocess.Popen([binary, scenario, str(RUNS[scenario])], cwd=ROOT, stdout=stream)
        _, status, usage = os.wait4(child.pid, 0)
        child.returncode = os.waitstatus_to_exitcode(status)
        if child.returncode:
            raise SystemExit(child.returncode)

        stream.seek(0)
        total, allocations, rss = map(int, stream.read().split())
        if scenario != "load" and (total == 0 or allocations):
            raise RuntimeError((scenario, total, allocations))

        return (usage.ru_utime + usage.ru_stime) * 1e6 / RUNS[scenario], rss // 1024 or usage.ru_maxrss


def main():
    with tempfile.TemporaryDirectory() as tmp:
        work = Path(tmp)
        (work / "workspace.blood").write_text('Workspace { members: ["timing", "badge"], toolchain: "0.0.23" }')

        for member in ["timing", "badge"]:
            (work / member).mkdir()

        for path in HERE.glob("*.blood"):
            if not path.name.endswith("_tests.blood"):
                shutil.copyfile(path, work / "badge" / path.name)

        (work / "timing/package.blood").write_text('Package { name: "timing", entry: "timing.main", deps: [Dep { name: "badge", caps: [] }] }')
        (work / "timing/main.blood").write_text(PROGRAM)
        binary = work / "run"
        subprocess.run(["blood", "build", "timing.main", "-o", binary], cwd=work, check=True)
        values = {key: [] for key in RUNS}

        for i in range(ROUNDS):
            for key in (RUNS if i % 2 == 0 else reversed(RUNS)):
                values[key].append(sample(binary, key))

        for key, rows in values.items():
            cpu, rss = zip(*rows)
            print(f"{key:7} CPU us/op {min(cpu):.3f}–{max(cpu):.3f} median {median(cpu):.3f}, "
                  f"peak RSS {min(rss)}–{max(rss)} KiB")


if __name__ == "__main__":
    main()
