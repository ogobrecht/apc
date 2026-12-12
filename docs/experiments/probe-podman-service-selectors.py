#!/usr/bin/env python3
"""Exercise named Service selectors in an isolated rootless Podman store."""

import argparse
from contextlib import contextmanager
import http.client
from http.server import BaseHTTPRequestHandler
import json
from pathlib import Path
import re
import shlex
import shutil
import socket
import socketserver
import subprocess
import tarfile
import tempfile
import threading
import time
from urllib.parse import parse_qs, urlencode, urlsplit


MUTATIONS = {
    "start": [],
    "stop": ["--time", "1"],
    "restart": ["--time", "1"],
    "rm": ["--force", "--time", "1"],
}
LITERAL = "spaces * ; $(echo expanded) --flag"
EXEC = [
    "/busybox", "sh", "-c",
    'read -r line; printf "identity=<%s> arg=<%s> stdin=<%s>\n" "$PROBE_IDENTITY" "$1" "$line"; '
    'printf "separate stderr\n" >&2; exit 42',
    "probe", LITERAL,
]


def run(command, *, expected=0, stdin=None):
    result = subprocess.run(command, input=stdin, text=True, capture_output=True, timeout=30)
    print(
        f"+ {shlex.join(command)}\nexit {result.returncode} "
        f"stdout={result.stdout!r} stderr={result.stderr!r}",
        flush=True,
    )
    if expected is not None:
        assert result.returncode == expected, command
    return result


class UnixHTTP(http.client.HTTPConnection):
    def __init__(self, path):
        super().__init__("localhost", timeout=30)
        self.path = path

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX)
        self.sock.settimeout(self.timeout)
        self.sock.connect(str(self.path))


def request(path, method, route, body=None):
    conn = UnixHTTP(path)
    try:
        conn.request(method, route, body, {"Content-Type": "application/json"})
        response = conn.getresponse()
        return response.status, response.headers, response.read()
    finally:
        conn.close()


def api(path, method, route, expected, body=None):
    status, _, payload = request(path, method, route, None if body is None else json.dumps(body))
    print(f"{method} {route} -> HTTP {status} {payload!r}", flush=True)
    assert status == expected, (method, route, status, payload)
    return json.loads(payload) if payload.strip() else None


@contextmanager
def intercept_selection(backend, proxy, original, replace):
    """Complete one real filtered list, then swap before releasing its response."""
    calls = []
    errors = []

    class Handler(BaseHTTPRequestHandler):
        def forward(self):
            try:
                status, headers, payload = request(backend, self.command, self.path)
                print(f"{self.command} {self.path} -> HTTP {status} {payload!r}", flush=True)
                calls.append((self.command, self.path))
                url = urlsplit(self.path)
                if url.path.endswith("/containers/json"):
                    filters = json.loads(parse_qs(url.query)["filters"][0])
                    assert filters["id"] == [f"^{original}$"], filters
                    assert [row["Id"] for row in json.loads(payload)] == [original], payload
                    replace()
                self.send_response(status)
                for header in ("API-Version", "Libpod-API-Version", "Content-Type"):
                    if header in headers:
                        self.send_header(header, headers[header])
                self.send_header("Content-Length", str(len(payload)))
                self.end_headers()
                self.wfile.write(payload)
            except Exception as error:
                errors.append(error)
                self.send_error(500)

        do_GET = do_POST = do_DELETE = forward

        def log_message(self, *_):
            pass

    with socketserver.UnixStreamServer(str(proxy), Handler) as server:
        worker = threading.Thread(target=server.serve_forever)
        worker.start()
        try:
            yield calls
        finally:
            server.shutdown()
            worker.join()
            proxy.unlink()
    assert not errors, errors


class Probe:
    def __init__(self, root, podman, sandbox):
        self.root = root
        self.store_root = root / "store"
        self.run_root = root / "run"
        self.local = [
            podman,
            "--remote=false",
            "--root", str(self.store_root),
            "--runroot", str(self.run_root),
            "--tmpdir", str(root / "tmp"),
            "--storage-driver=vfs",
        ]
        self.label = f"org.apc.selector-probe={root.name}"
        self.image = f"localhost/{root.name}"
        self.sandbox_flags = []
        if sandbox:
            empty = root / "empty"
            empty.mkdir()
            self.sandbox_flags = [
                "--uts=host",
                "--volume", f"{empty}:/proc:ro",
                "--volume", f"{empty}:/sys/fs/cgroup:ro",
                "--volume", "/dev/pts:/dev/pts:rw",
            ]

    def setup(self, busybox):
        info_format = (
            "rootless={{.Host.Security.Rootless}} remote={{.Host.ServiceIsRemote}}\n"
            "graph={{.Store.GraphRoot}} run={{.Store.RunRoot}}\n"
            "database={{.Host.DatabaseBackend}} network={{.Host.NetworkBackend}} "
            "storage={{.Store.GraphDriverName}} kernel={{.Host.Kernel}}\n"
            "{{.Host.Distribution.Distribution}} {{.Host.Distribution.Version}} "
            "{{.Host.Arch}}\n{{.Host.OCIRuntime.Version}}\n{{.Host.Conmon.Version}}"
        )
        engine_info = run(self.local + ["info", "--format", info_format]).stdout.splitlines()
        assert engine_info[:2] == [
            "rootless=true remote=false",
            f"graph={self.store_root} run={self.run_root}",
        ]
        run(self.local + ["version"])
        archive = self.root / "rootfs.tar"
        with tarfile.open(archive, "w") as tar:
            busybox_entry = tar.gettarinfo(busybox, "busybox")
            busybox_entry.uid = busybox_entry.gid = 0
            busybox_entry.uname = busybox_entry.gname = "root"
            with open(busybox, "rb") as binary:
                tar.addfile(busybox_entry, binary)
        run(self.local + ["import", "--quiet", str(archive), self.image])

    def create(self, name, identity, running):
        args = [
            "create",
            "--network=none",
            "--pull=never",
            "--stop-timeout=1",
            "--stop-signal=KILL",
            "--label", self.label,
            "--name", name,
            "--env", f"PROBE_IDENTITY={identity}",
            *self.sandbox_flags,
            self.image, "/busybox", "sleep", "300",
        ]
        cid = run(self.local + args).stdout.strip()
        assert re.fullmatch("[0-9a-f]{64}", cid), cid
        if running:
            run(self.local + ["start", cid])
        inspected = run(self.local + ["container", "inspect", "--format",
                                      '{{.Name}} {{index .Config.Labels "org.apc.selector-probe"}}', cid])
        assert inspected.stdout.strip() == f"{name} {self.root.name}"
        assert self.state(cid)[0] == ("running" if running else "created")
        return cid

    def state(self, cid):
        result = run(self.local + ["ps", "-aq", "--no-trunc", "--filter", f"id=^{cid}$"])
        if not result.stdout.strip():
            print(f"{cid} absent", flush=True)
            return None
        assert result.stdout.strip() == cid
        result = run(self.local + ["container", "inspect", "--format",
                                  "{{.ID}} {{.State.Status}} {{.State.StartedAt}}", cid])
        actual, status, started = result.stdout.strip().split(maxsplit=2)
        assert actual == cid
        return status, started

    def remove(self, cid):
        run(self.local + ["rm", "--force", "--time", "1", cid])

    def exercise(self, command, action, original, tracked, identity, filtered):
        before = self.state(tracked)
        selector = ["--filter", f"id=^{original}$"] if filtered else [original]
        args = (["container", action, *MUTATIONS[action], *selector]
                if action != "exec" else ["exec", "-i", *selector, *EXEC])
        result = run(command + args, expected=None, stdin="pipe input\n" if action == "exec" else None)
        after = self.state(tracked)
        hits = identity == "original" or (identity == "id-name" and not filtered)
        if filtered and action == "exec":
            assert result.returncode == 125 and "unknown flag" in result.stderr
            assert not result.stdout and after == before
        elif hits and action == "exec":
            assert result.returncode == 42 and after == before
            assert result.stdout == f"identity=<{identity}> arg=<{LITERAL}> stdin=<pipe input>\n"
            assert result.stderr == "separate stderr\n"
        elif not hits:
            assert after == before and not result.stdout
            if filtered or action == "rm":
                assert result.returncode == 0 and not result.stderr
            else:
                assert result.returncode == 125 and "no such container" in result.stderr.lower()
        else:
            assert result.returncode == 0 and not result.stderr
            assert result.stdout.strip() == original, result.stdout
            if action == "rm":
                assert after is None
            elif action == "stop":
                assert after == ("exited", before[1]), (before, after)
            else:
                assert after[0] == "running" and after[1] != before[1], (before, after)

    def matrix(self, command, mode):
        for action in (*MUTATIONS, "exec"):
            for filtered in (False, True):
                print(f"\n=== {mode} {action} {'filter' if filtered else 'positional'} ===", flush=True)
                name = f"{self.root.name}-{action}"
                original = self.create(name, "original", running=action != "start")
                self.exercise(command, action, original, original, "original", filtered)
                if self.state(original) is not None:
                    self.remove(original)
                self.exercise(command, action, original, original, "missing", filtered)
                for replacement_name, identity in ((name, "same-name"), (original, "id-name")):
                    replacement = self.create(replacement_name, identity, running=action != "start")
                    assert replacement != original
                    self.exercise(command, action, original, replacement, identity, filtered)
                    assert self.state(original) is None
                    if self.state(replacement) is not None:
                        self.remove(replacement)

        cid = self.create(f"{self.root.name}-tty", "original", running=True)
        before = self.state(cid)
        for action, flags in MUTATIONS.items():
            invalid = run(command + ["container", action, *flags, "--filter", f"id=^{cid}$",
                                     "--filter", "apc-unknown=fail"], expected=None)
            assert invalid.returncode == 125 and not invalid.stdout and "invalid filter" in invalid.stderr
        assert self.state(cid) == before
        result = run(command + ["exec", "-t", cid, "/busybox", "sh", "-c",
                                'test -t 0 && test -t 1 && test -t 2 && '
                                'printf "tty stdout\n"; printf "tty stderr\n" >&2; exit 43'],
                     expected=43)
        assert result.stdout == "tty stdout\ntty stderr\n" and not result.stderr
        assert self.state(cid) == before
        self.remove(cid)

    def races(self, client, backend):
        for action in MUTATIONS:
            print(f"\n=== remote filtered {action} after list ===", flush=True)
            original = self.create(f"{self.root.name}-{action}", "original", running=action != "start")
            replacement = None
            before = None

            def replace():
                nonlocal replacement, before
                self.remove(original)
                replacement = self.create(original, "id-name", running=action != "start")
                before = self.state(replacement)

            proxy = self.root / "proxy.sock"
            command = client + ["--url", f"unix://{proxy}"]
            with intercept_selection(backend, proxy, original, replace) as calls:
                result = run(command + ["container", action, *MUTATIONS[action],
                                        "--filter", f"id=^{original}$"])
            assert replacement and not result.stderr
            method, route = calls[-1]
            assert method == ("DELETE" if action == "rm" else "POST")
            assert urlsplit(route).path.endswith(f"/containers/{original}" +
                                                 ("" if action == "rm" else f"/{action}"))
            assert result.stdout.strip() == (replacement if action == "rm" else original)
            after = self.state(replacement)
            if action == "rm":
                assert after is None
            elif action == "stop":
                assert after == ("exited", before[1])
            else:
                assert after[0] == "running" and after[1] != before[1]
            if after is not None:
                self.remove(replacement)
            assert self.state(original) is None

    def api_checks(self, backend):
        prefix = "/v6.2.1/libpod"
        original = self.create(f"{self.root.name}-session", "original", running=True)
        filters = urlencode({"filters": json.dumps({"id": [f"^{original}$"]})})
        rejected = api(backend, "POST", f"{prefix}/containers/prune?{filters}", 500)
        assert "id is an invalid filter" in rejected["cause"]

        def create_session(expected_container):
            session = api(backend, "POST", f"{prefix}/containers/{original}/exec", 201,
                          {"Cmd": ["/busybox", "touch", "/session-ran"]})["Id"]
            route = f"{prefix}/exec/{session}"
            inspected = api(backend, "GET", f"{route}/json", 200)
            assert inspected["ContainerID"] == expected_container and not inspected["Running"]
            return route

        route = create_session(original)
        api(backend, "POST", f"{route}/start", 200, {"Detach": True})
        run(self.local + ["exec", original, "/busybox", "sh", "-c",
                          'for delay in 1 1 1; do test -f /session-ran && exit 0; '
                          '/busybox sleep "$delay"; done; exit 1'])

        stale = create_session(original)
        self.remove(original)
        replacement = self.create(original, "id-name", running=True)
        before = self.state(replacement)
        api(backend, "POST", f"{stale}/start", 404, {"Detach": True})
        # A session created after the name swap fails the ContainerID check.
        wrong = create_session(replacement)
        api(backend, "POST", f"{wrong}/remove", 200, {"Force": True})
        api(backend, "GET", f"{wrong}/json", 404)
        run(self.local + ["exec", replacement, "/busybox", "test", "!", "-e", "/session-ran"])
        assert self.state(replacement) == before
        self.remove(replacement)


def main():
    if not __debug__:
        raise SystemExit("Run this probe with Python assertions enabled.")
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("busybox", help="path to a static BusyBox binary")
    parser.add_argument("podman", help="local Podman executable or wrapper")
    parser.add_argument("remote", help="standalone Podman remote executable")
    parser.add_argument("--sandbox", action="store_true", help="use Linux sandbox mount workarounds")
    args = parser.parse_args()
    root = Path(tempfile.mkdtemp(prefix="apc-select-", dir="/tmp")).resolve()
    print(f"Disposable backend {root}", flush=True)
    probe = Probe(root, args.podman, args.sandbox)
    probe.setup(Path(args.busybox).resolve())
    probe.matrix(probe.local, "local")
    backend = root / "api.sock"
    client = [args.remote]
    with (root / "service.log").open("w") as log:
        with subprocess.Popen(probe.local + ["system", "service", "--time", "0", f"unix://{backend}"],
                              stdout=log, stderr=log) as service:
            try:
                for _ in range(100):
                    if backend.exists() or service.poll() is not None:
                        break
                    time.sleep(0.05)
                remote = client + ["--url", f"unix://{backend}"]
                run(remote + ["version"])
                probe.matrix(remote, "remote")
                probe.races(client, backend)
                probe.api_checks(backend)
            finally:
                service.terminate()
                service.wait(timeout=10)
    run(probe.local + ["image", "rm", probe.image])
    shutil.rmtree(root)
    print("Service selector probe passed.", flush=True)


if __name__ == "__main__":
    main()
