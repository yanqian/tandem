#!/usr/bin/env python3
"""Run the registered M25 workload. Only --execute invokes the subscription."""
import argparse, fcntl, hashlib, json, os, pathlib, shutil, signal, subprocess, sys, tempfile, time

P = pathlib.Path
HERE = P(__file__).resolve().parent
ROOT = HERE.parents[1]
FIXTURE = ROOT / "fixtures/m25"
TASKS = ROOT / "runtime/examples/m25"
MODEL = "gpt-6.2-astra"
IDS = [f"D{i}" for i in range(31, 41)]
REG = HERE / "registration.json"
os.umask(0o077)

def require(ok, why):
    if not ok:
        raise ValueError(why)

def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()

def contract(task):
    return TASKS / (task.lower() + ".yaml")

def ms():
    return time.time_ns() // 1000000

def fixture(path):
    require(all(x.is_file() and not x.is_symlink() for x in FIXTURE.iterdir()), "fixture entry")
    shutil.copytree(FIXTURE, path)
    env = dict(PATH="/usr/bin:/bin", GIT_CONFIG_GLOBAL="/dev/null", GIT_CONFIG_NOSYSTEM="1")
    for role in ("AUTHOR", "COMMITTER"):
        for key, val in [("NAME", "Tandem Fixtures"), ("EMAIL", "fixtures@example.org"),
                         ("DATE", "2000-01-01T00:00:00Z")]:
            env["GIT_" + role + "_" + key] = val
    def git(*args):
        return subprocess.check_output(["git", *args], cwd=path, env=env).decode().strip()
    git("init", "-q", "--object-format=sha1")
    git("add", ".")
    git("commit", "-qm", "M25 shared baseline")
    return git("rev-parse", "HEAD"), git("rev-parse", "HEAD^{tree}")

def validate(binary=None):
    reg = json.loads(REG.read_bytes())
    require(reg["model"] == MODEL and [t["id"] for t in reg["tasks"]] == IDS, "roster")
    require(reg["runner_sha256"] == sha(P(__file__)), "driver changed")
    require(reg["local_edits"] is True and reg["timeout_ms"] == 1200000
            and reg["threshold_ms"] == 300000, "protocol")
    if binary is not None:
        require(reg["binary_sha256"] == sha(binary), "runtime changed")
    for item in reg["tasks"]:
        path = contract(item["id"])
        require(sha(path) == item["contract_sha256"], "contract changed")
        require(item["checks"] > item["parallel"] > 0 and len(item["suite_sha256"]) == 64, "oracle")
        if binary is None:
            continue
        data = subprocess.check_output([binary, "inspect", path], timeout=10)
        summary = json.loads(data)
        require(summary["id"] == item["id"] and len(summary["criteria"]) == 4
                and summary["depends"] == [] and summary["files"] == ["preview.go", "preview_test.go"], "contract scope")
    with tempfile.TemporaryDirectory() as tmp:
        require(fixture(P(tmp) / "base") == (reg["base"], reg["tree"]), "fixture changed")
    return reg

def trial(batch, binary, job, reg, lock):
    task = job["id"]
    lab = batch / task
    lab.mkdir(mode=0o700)
    project = lab / "project"
    base, tree = fixture(project)
    require((base, tree) == (reg["base"], reg["tree"]), "fixture changed")
    yaml = lab / "contract.yaml"
    shutil.copyfile(contract(task), yaml)
    require(sha(yaml) == job["contract_sha256"], "contract drift")
    exe = lab / "tandem"
    shutil.copy(binary, exe)
    require(sha(exe) == reg["binary_sha256"], "runtime drift")
    with (lab / "observations.jsonl").open("x") as log:
        def record(event, start, data):
            print(json.dumps(dict(event=event, started_ms=start, ended_ms=ms(), data=data)), file=log)
            log.flush()
            os.fsync(log.fileno())

        def cli(*args, cutoff=None):
            start = ms()
            process = subprocess.Popen([exe, "--project", project, *args], cwd=lab,
                stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, pass_fds=(lock.fileno(),))
            timed_out = False
            try:
                out = process.communicate(timeout=max(0, cutoff-time.monotonic()) if cutoff else 90)[0]
            except subprocess.TimeoutExpired:
                timed_out = True
                process.send_signal(signal.SIGINT)
                try:
                    out = process.communicate(timeout=15)[0]
                except subprocess.TimeoutExpired:
                    process.kill()
                    out = process.communicate()[0]
            except BaseException:
                process.send_signal(signal.SIGINT)
                process.wait(timeout=20)
                raise
            try:
                result = json.loads(out)
            except ValueError:
                result = None
            if process.returncode or result is None or timed_out:
                record(args[0], start, dict(command_failed=True, timed_out=timed_out))
                return None
            record(args[0], start, result)
            return result

        record("registration", ms(), dict(id=task, model=MODEL, base=base, tree=tree,
               local_edits=True, contract_sha256=sha(yaml)))
        require(cli("init", "--model", MODEL, "--local-edits", "--allow", "preview.go",
                    "--allow", "preview_test.go") == {"ok": True}, "init failed")
        require(cli("doctor") == {"ok": True}, "doctor failed")
        cutoff = time.monotonic() + 1200
        require(cli("add", yaml, cutoff=cutoff) == {"ok": True}, "add failed")
        q = cli("queue", cutoff=cutoff)
        require(q and q["total"] == 1 and q["ready"] == [task], "queue not isolated")
        worker = cli("worker", "--once", "--keep-awake", cutoff=cutoff)
        cli("queue")
        timing = cli("timing", task)
        verify = cli("verify")
        if timing:
            print(task, timing["state"], timing["total_ms"], "ms", "candidates", timing["candidates"], flush=True)
        return bool(worker and timing and timing["state"] == "delivered" and verify == {"ok": True})

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    source = parser.add_mutually_exclusive_group(required=True)
    source.add_argument("--binary", type=P, help="registered Tandem executable")
    source.add_argument("--check-inputs", action="store_true", help="offline fixture and contract checks")
    parser.add_argument("--batch", type=P, help="private directory for one fixed batch")
    parser.add_argument("--execute", action="store_true", help="invoke the real model")
    parser.add_argument("--one", action="store_true", help="start only the next untouched task")
    args = parser.parse_args()
    if args.check_inputs:
        require(not args.execute and not args.one, "offline checks only")
        validate()
        print("M25 fixture and ten registered public inputs match.")
        return
    binary = args.binary.resolve(strict=True)
    reg = validate(binary)
    if not args.execute:
        print("Validated ten contracts, baseline, driver and binary. No subscription used.")
        return
    require(args.batch is not None, "supply --batch")
    batch = args.batch.resolve()
    batch.mkdir(mode=0o700, parents=True, exist_ok=True)
    require(batch.stat().st_mode & 0o077 == 0, "batch must be private")
    with (batch / ".lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        snapshot = batch / "registration.json"
        if not snapshot.exists():
            require(set(batch.iterdir()) == {batch / ".lock"}, "unregistered batch")
            shutil.copyfile(REG, snapshot)
        require(sha(snapshot) == sha(REG), "registration mismatch")
        failed = False
        for item in reg["tasks"]:
            lab = batch / item["id"]
            if lab.exists():
                # Opening a lab consumes its single sample, even after interruption.
                if not (lab / "complete").is_file():
                    failed = True
                continue
            print("Starting", item["id"], flush=True)
            try:
                if trial(batch, binary, item, reg, lock):
                    (lab / "complete").touch(exist_ok=False)
                else:
                    failed = True
            except (ValueError, OSError, subprocess.SubprocessError) as exc:
                print(item["id"], type(exc).__name__, str(exc), file=sys.stderr, flush=True)
                failed = True
                # An infrastructure error before confirmation requires operator inspection.
                log = lab / "observations.jsonl"
                if not log.exists() or not any(json.loads(line)["event"] == "add" for line in log.read_bytes().splitlines()):
                    break
            if args.one:
                break
        if failed:
            sys.exit(1)

if __name__ == "__main__":
    main()
