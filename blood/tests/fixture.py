"""Local-only fixtures. Each run creates a disposable, CPU-limited Valkey."""

import contextlib
import http.client
import os
import pathlib
import resource
import socket
import subprocess
import time

import redis

ROOT = pathlib.Path(__file__).resolve().parents[2]
ENGINE = os.getenv("CONTAINER_ENGINE", "docker")
IMAGE = "docker.io/valkey/valkey:9.2.2@sha256:22f273e7b88e7ff2abfac232b271e59fba00108419728a68208be93ca47cb268"
HOST = "127.0.0.1"


def port():
    with socket.socket() as s:
        s.bind((HOST, 0))
        return s.getsockname()[1]


def wait(fn, timeout=5):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        try:
            if fn():
                return
        except (OSError, redis.RedisError, http.client.HTTPException):
            pass

        time.sleep(0.03)

    raise AssertionError(f"timeout waiting for {fn}")


class Valkey:
    def __init__(self):
        self.name = f"abacus-blood-test-{os.getpid()}"
        self.port = port()
        self.conn = redis.Redis(host=HOST, port=self.port, socket_timeout=3)

    def command(self, *args):
        subprocess.run([ENGINE, *args, self.name], check=True, stdout=subprocess.DEVNULL)

    def __enter__(self):
        subprocess.run([ENGINE, "run", "--name", self.name, "--cpus=1.5", "--network", "bridge", "-d",
                        "-p", f"{HOST}:{self.port}:6379", IMAGE, "valkey-server",
                        "--save", "", "--appendonly", "no"], check=True, stdout=subprocess.DEVNULL)

        try:
            wait(self.conn.ping)
        except BaseException:
            self.command("rm", "-f")
            raise

        return self

    def __exit__(self, *args):
        self.command("rm", "-f")


class Server:
    def __init__(self, db, exe=ROOT / "blood/abacus", limit=None, **values):
        self.port = port()
        self.metrics = port()
        while self.metrics == self.port:
            self.metrics = port()

        self.addr = f"{HOST}:{self.port}"
        env = dict(PATH=os.environ["PATH"], PORT=str(self.port), METRICS_ADDR=f"{HOST}:{self.metrics}",
                   SENTRY_ENABLED="false", PPROF_ENABLED="false", REDIS_HOST=HOST,
                   REDIS_PORT=str(db.port), REDIS_DB="0", RATE_LIMIT_ENABLED="false", GOMEMLIMIT="400MiB")
        env.update(values)
        self.proc = subprocess.Popen(
            [str(exe)], cwd=ROOT, env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
            preexec_fn=(lambda: resource.setrlimit(resource.RLIMIT_NOFILE, (limit, limit))) if limit else None)

        try:
            wait(self.started)
        except BaseException:
            self.stop()
            raise

    def started(self):
        assert self.proc.poll() is None, f"server exited {self.proc.returncode}"
        return self.request("/healthcheck")[0] == 200

    def request(self, path, method="GET", metrics=False, **headers):
        with contextlib.closing(http.client.HTTPConnection(HOST, self.metrics if metrics else self.port, timeout=6)) as c:
            c.request(method, path, headers=headers)
            r = c.getresponse()

            return r.status, r.read(), dict(r.getheaders())

    def metric(self, name):
        lines = self.request("/metrics", metrics=True)[1].decode().splitlines()
        return float(next(x.split()[-1] for x in lines if x.startswith(name + " ")))

    def socket(self):
        return socket.create_connection((HOST, self.port), timeout=6)

    def stop(self):
        if self.proc.poll() is None:
            self.proc.terminate()

            try:
                self.proc.wait(8)
            except subprocess.TimeoutExpired:
                self.proc.kill()
                self.proc.wait()
                raise

        assert self.proc.returncode == 0 or getattr(self, "killed_after_sample", False), f"server exit {self.proc.returncode}"

    def __enter__(self):
        return self

    def __exit__(self, *args):
        self.stop()
