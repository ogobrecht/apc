#!/usr/bin/env python3
"""Verify Client launch and whole-pod operations in a disposable Linux store."""

import argparse
from contextlib import contextmanager
import http.client
from http.server import BaseHTTPRequestHandler
from itertools import product
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import signal
import socket
import socketserver
import subprocess
import tarfile
import tempfile
import threading
import time
from urllib.parse import urlencode, urlsplit
from uuid import uuid4


def report(command, status, stdout, stderr):
    print(f"+ {shlex.join(command)}\nexit {status} stdout={stdout!r} stderr={stderr!r}", flush=True)


def remove_by_id_flags(cid):
    return ["--force", "--time", "1", "--filter", f"id=^{cid}$"]


def run(command, expected=0, stdin=""):
    result = subprocess.run(command, input=stdin, text=True, capture_output=True, timeout=30)
    report(command, result.returncode, result.stdout, result.stderr)
    if expected is not None:
        assert result.returncode == expected, command
    return result


def request(sock, method, route, body=None, headers=None):
    connection = http.client.HTTPConnection("localhost", timeout=15)
    try:
        connection.sock = socket.socket(socket.AF_UNIX)
        connection.sock.settimeout(15)
        connection.sock.connect(str(sock))
        connection.request(method, route, body, headers or {})
        response = connection.getresponse()
        payload = response.read()
        print(f"{method} {route} -> HTTP {response.status} {payload!r}", flush=True)
        return response.status, response.headers, payload
    finally:
        connection.close()


@contextmanager
def gate_request(backend, proxy, method, suffix, *, forward_first):
    """Hold one mutation before dispatch or after commit, then drop its response."""
    reached, release, finished = (threading.Event() for _ in range(3))
    errors = []

    class Relay(BaseHTTPRequestHandler):
        def forward(self):
            try:
                selected = self.command == method and urlsplit(self.path).path.endswith(suffix)
                body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
                headers = {"Content-Type": self.headers.get("Content-Type", "application/json")}
                if selected:
                    print(f"Intercept {self.command} {self.path} ({forward_first=})", flush=True)
                    if not forward_first:
                        reached.set()
                        assert release.wait(10)
                status, upstream, payload = request(backend, self.command, self.path, body, headers)
                if selected:
                    assert 200 <= status < 300, status
                    if forward_first:
                        reached.set()
                        assert release.wait(10)
                    finished.set()
                    return
                self.send_response(status)
                for header in ("API-Version", "Libpod-API-Version", "Content-Type"):
                    if header in upstream:
                        self.send_header(header, upstream[header])
                self.send_header("Content-Length", str(len(payload)))
                self.end_headers()
                self.wfile.write(payload)
            except Exception as error:
                errors.append(error)
                reached.set()
                finished.set()

        do_GET = do_POST = do_DELETE = do_HEAD = forward

        def log_message(self, *_):
            pass

    with socketserver.ThreadingUnixStreamServer(str(proxy), Relay) as server:
        worker = threading.Thread(target=server.serve_forever)
        worker.start()
        try:
            yield reached, release, finished
        finally:
            release.set()
            server.shutdown()
            worker.join()
            proxy.unlink()
    assert not errors, errors


class Probe:
    def __init__(self, root, podman, sandbox):
        self.root = root
        self.local = [podman, "--remote=false", "--root", str(root / "store"),
                      "--runroot", str(root / "run"), "--tmpdir", str(root / "tmp"),
                      "--storage-driver=vfs", "--events-backend=file"]
        self.image = f"localhost/apc-client-{uuid4().hex}"
        self.owner = {"managed_by": "apc", "apc.project_id": uuid4().hex}
        self.pod_flags = ["--network=none", "--share-parent=false"]
        self.container_flags = ["--pull=never", "--stop-timeout=1"]
        self.sandbox = sandbox
        if sandbox:
            empty = root / "empty"
            empty.mkdir()
            mounts = ["--uts=host", "-v", f"{empty}:/proc:ro",
                      "-v", f"{empty}:/sys/fs/cgroup:ro", "-v", "/dev/pts:/dev/pts"]
            self.pod_flags += ["--share=ipc,net", *mounts]
            self.container_flags += ["--uts=host"]
        self.backend = root / "api.sock"

    @staticmethod
    def labels(mapping):
        return [arg for key, value in mapping.items() for arg in ("--label", f"{key}={value}")]

    def setup(self, busybox):
        info = run(self.local + ["info", "--format",
                                 "{{.Host.Security.Rootless}} {{.Host.ServiceIsRemote}}\n"
                                 "{{.Store.GraphRoot}} {{.Store.RunRoot}}\n"
                                 "{{.Host.DatabaseBackend}} {{.Store.GraphDriverName}} "
                                 "{{.Host.NetworkBackend}} {{.Host.EventLogger}} {{.Host.Kernel}}\n"
                                 "{{.Host.Distribution.Distribution}} {{.Host.Distribution.Version}} "
                                 "{{.Host.Arch}}\n{{.Host.OCIRuntime.Version}}\n{{.Host.Conmon.Version}}"])
        assert info.stdout.splitlines()[:2] == ["true false", f"{self.root}/store {self.root}/run"]
        run(self.local + ["version"])
        archive = self.root / "rootfs.tar"
        with tarfile.open(archive, "w") as tar:
            entry = tar.gettarinfo(busybox, "busybox")
            entry.uid = entry.gid = 0
            entry.uname = entry.gname = "root"
            with Path(busybox).open("rb") as binary:
                tar.addfile(entry, binary)
        run(self.local + ["import", "--quiet", str(archive), self.image])

    @staticmethod
    def ident(value):
        assert re.fullmatch(r"[a-f0-9]{64}", value), value
        return value

    def pod(self, name):
        return self.ident(run(self.local + ["pod", "create", "--name", name,
                                           "--infra-image", self.image, "--infra-command",
                                           "/busybox sleep 600", *self.pod_flags,
                                           *self.labels(self.owner)]).stdout.strip())

    def pod_state(self, pod):
        data = run(self.local + ["pod", "inspect", "--format",
                                 "{{.Id}}\n{{.Name}}\n{{json .Labels}}\n"
                                 "{{.InfraContainerID}}\n{{json .Containers}}", pod])
        actual, name, labels, infra, containers = data.stdout.splitlines()
        assert actual == pod and json.loads(labels) == self.owner
        members = {member["Id"] for member in json.loads(containers)}
        assert infra in members
        return name, infra, members

    def flags(self, name, pod, labels, *options):
        placement = ["--pod", pod] if pod else ["--network=none"]
        return [*self.container_flags, *placement, "--name", name, *self.labels(labels), *options]

    def client_flags(self, name, pod, token, *options):
        return self.flags(name, pod, self.client_labels(token), *options)

    def client_labels(self, token):
        return {**self.owner, "apc.role": "client", "apc.name": "probe", "apc.probe.invocation": token}

    def create(self, cli, flags, workload=("/busybox", "sleep", "300")):
        return self.ident(run(cli + ["create", *flags, self.image, *workload]).stdout.strip())

    def ids(self, kind, *filters):
        output = run(self.local + [kind, "ls", "--quiet", "--no-trunc",
                                   *(["--all"] if kind == "container" else []),
                                   *(arg for item in filters for arg in ("--filter", item))])
        return [self.ident(cid) for cid in output.stdout.splitlines()]

    def state(self, cid, *, name=None, pod=None, labels=None):
        if not self.ids("container", f"id=^{cid}$"):
            return None
        result = run(self.local + ["container", "inspect", "--format",
                                  "{{.ID}}\n{{.Name}}\n{{.Pod}}\n{{json .Config.Labels}}\n"
                                  "{{json .State}}", cid])
        actual, actual_name, actual_pod, actual_labels, state = result.stdout.splitlines()
        assert actual == cid
        if name is not None:
            assert actual_name == name
        if pod is not None:
            assert actual_pod == pod
        if labels is not None:
            assert json.loads(actual_labels) == labels
        return json.loads(state)

    def recover(self, token, name, pod, count=1):
        ids = self.ids("container", f"label=apc.probe.invocation={token}")
        assert len(ids) == count, ids
        if count != 1:
            return None
        (cid,) = ids
        state = self.state(cid, name=name, pod=pod, labels=self.client_labels(token))
        assert state is not None
        return cid, state

    def cleanup(self, cid):
        result = run(self.local + ["container", "rm", *remove_by_id_flags(cid)])
        assert result.stdout.strip() == cid
        assert self.state(cid) is None

    def rm_pod(self, pod):
        run(self.local + ["pod", "rm", "--force", "--time", "1", pod])

    def identity(self, cli, mode):
        print(f"=== {mode} pod identity ===", flush=True)
        for action in ("assign", "restart", "rm"):
            name = f"pod-{action}"
            original = self.pod(name)
            _, infra, _ = self.pod_state(original)
            token = uuid4().hex
            flags = self.client_flags("identity-client", original, token)
            if action == "assign":
                cid = self.create(cli, flags)
                assert self.recover(token, "identity-client", original)[0] == cid
                self.cleanup(cid)
            elif action == "restart":
                run(cli + ["pod", "restart", original])
                assert self.state(infra)["Running"]
            if action == "rm":
                run(cli + ["pod", "rm", original])
            else:
                self.rm_pod(original)
            assert original not in self.ids("pod") and self.state(infra) is None
            for replacement_name in (None, name, original):
                self.check_pod_replacement(cli, action, original, replacement_name, token, flags)

    def check_pod_replacement(self, cli, action, original, replacement_name, token, assignment_flags):
        replacement = self.pod(replacement_name) if replacement_name else None
        resolves_by_name = replacement_name == original
        replacement_remains = bool(replacement) and not (action == "rm" and resolves_by_name)
        if replacement:
            _, infra, members = self.pod_state(replacement)

        if action == "assign":
            result = run(cli + ["create", *assignment_flags, self.image, "/busybox", "true"],
                         expected=0 if resolves_by_name else 125)
            if resolves_by_name:
                cid = self.ident(result.stdout.strip())
                recovered, state = self.recover(token, "identity-client", replacement)
                assert recovered == cid and state["Status"] == "created"
                self.cleanup(cid)
        else:
            args = ["pod", action]
            if action == "rm":
                args += ["--force", "--time", "1"]
            expected_status = 0 if resolves_by_name or action == "rm" else 125
            result = run(cli + [*args, original], expected=expected_status)
            assert result.stdout.strip() == (replacement if resolves_by_name else "")
            if action == "rm":
                assert (replacement in self.ids("pod")) == replacement_remains
            if replacement_remains:
                assert self.state(infra)["Running"] == resolves_by_name

        if replacement_remains:
            assert self.pod_state(replacement)[2] == members
            self.rm_pod(replacement)

    def pod_races(self, cli, mode):
        for late, action in product(("member", "client"), ("restart", "rm")):
            print(f"=== {mode} late {late} before {action} ===", flush=True)
            pod = self.pod(f"late-{late}-{action}")
            sibling_labels = {**self.owner, "apc.role": "service", "apc.name": "sibling"}
            sibling = self.create(self.local, self.flags("sibling", pod, sibling_labels))
            expected_members = {sibling}
            if late == "client":
                cid = self.create(self.local, self.client_flags("late", pod, uuid4().hex))
                assert not self.state(cid)["Running"]
                expected_members.add(cid)
            _, infra, members = self.pod_state(pod)
            assert members == expected_members | {infra}
            if late == "member":
                cid = self.create(self.local, self.flags("late", pod, {"apc.probe": self.root.name}))
            else:
                run(self.local + ["container", "start", cid])
            before = self.state(cid, pod=pod)
            result = run(cli + ["pod", action, pod], expected=None)
            after = self.state(cid)
            sibling_after = self.state(sibling)
            infra_after = self.state(infra)
            if action == "restart":
                assert result.returncode == 0
                assert after["Running"] and after["StartedAt"] != before["StartedAt"]
                assert sibling_after["Running"] and infra_after["Running"]
            elif late == "member":
                assert result.returncode == 0 and after is sibling_after is infra_after is None
            else:
                assert result.returncode == 125 and after["Running"]
                assert after["StartedAt"] == before["StartedAt"]
                assert sibling_after is None and infra_after["Running"]
                run(cli + ["pod", "rm", "--force", "--time", "1", pod])
                assert self.state(cid) is None and self.state(infra) is None
            if pod in self.ids("pod"):
                self.pod_state(pod)
                self.rm_pod(pod)

    def creation(self, cli, mode, pod):
        print(f"=== {mode} create and run failures ===", flush=True)
        incumbent = self.create(self.local, self.flags("occupied", None, self.owner))
        for operation in ("create", "run"):
            for name, image in (("occupied", self.image), ("free", "localhost/no-apc-image"),
                                ("occupied", "localhost/no-apc-image")):
                token = uuid4().hex
                flags = self.client_flags(name, pod, token)
                result = run(cli + [operation, *flags, image, "/busybox", "true"], expected=125)
                assert not result.stdout
                assert ("already in use" if image == self.image else "image") in result.stderr
                self.recover(token, name, pod, count=0)
        self.cleanup(incumbent)

        self.check_cidfiles(cli, pod)

    def check_cidfiles(self, cli, pod):
        cidfile = self.root / "client.cid"
        for operation, case in product(("create", "run"), ("fresh", "existing", "missing-parent")):
            token = uuid4().hex
            flags = self.client_flags("cidfile", pod, token)
            missing_parent = case == "missing-parent"
            path = self.root / "missing" / "client.cid" if missing_parent else cidfile
            if case == "existing":
                path.write_text("sentinel\n")
            result = run(cli + [operation, *flags, "--cidfile", str(path),
                                self.image, "/busybox", "true"],
                         expected=125 if missing_parent else 0)
            contents = path.read_text().strip() if path.exists() else None
            print(f"CID file {case}: {contents!r}", flush=True)
            matches = self.ids("container", f"label=apc.probe.invocation={token}")
            if missing_parent and operation == "run":
                assert not matches and contents is None and not result.stdout
            else:
                cid, state = self.recover(token, "cidfile", pod)
                assert state["Status"] == ("created" if operation == "create" else "exited")
                if missing_parent:
                    assert contents is None and not result.stdout
                else:
                    assert contents == cid
                    assert result.stdout.strip() == (cid if operation == "create" else "")
                self.cleanup(cid)
            path.unlink(missing_ok=True)

    def launch(self, cli, mode, pod):
        print(f"=== {mode} attached Client launch ===", flush=True)
        for name, options, workload, status, stdin in (
            ("pipe", ["-i"], ["/busybox", "sh", "-c",
                             'test ! -t 0 && test ! -t 1 && test ! -t 2 || exit 99; '
                             'read -r line; echo "out:$line"; echo "err:$line" >&2; exit 37'],
             37, "probe input\n"),
            ("tty", ["-it"], ["/busybox", "sh", "-c",
                             'test -t 0 && test -t 1 && test -t 2 || exit 99; '
                             'read -r line; echo "out:$line"; echo "err:tty" >&2; exit 23'],
             23, "probe input\n"),
            ("failed", ["-i"], ["/missing-executable"], None, ""),
        ):
            token = uuid4().hex
            cid = self.create(cli, self.client_flags(name, pod, token, *options), workload)
            _, before = self.recover(token, name, pod)
            command = cli + ["start", "-ai", "--filter", f"id=^{cid}$"]
            if name == "tty":
                command = ["script", "-qefc", shlex.join(command), "/dev/null"]
            result = run(command, expected=status, stdin=stdin)
            _, after = self.recover(token, name, pod)
            if name == "failed":
                assert result.returncode != 0 and not after["Running"]
                assert after["StartedAt"] == before["StartedAt"]
            else:
                assert after["Status"] == "exited" and after["ExitCode"] == status
                assert after["StartedAt"] != before["StartedAt"]
                assert after["FinishedAt"] != before["FinishedAt"]
                if name == "pipe":
                    assert result.stdout == "out:probe input\n" and result.stderr == "err:probe input\n"
                else:
                    assert "out:probe input" in result.stdout and "err:tty" in result.stdout
                    assert not result.stderr
            self.cleanup(cid)
        token = uuid4().hex
        replacement = self.create(self.local, self.client_flags(cid, pod, token))
        result = run(cli + ["start", "-ai", "--filter", f"id=^{cid}$"])
        assert not result.stdout and not result.stderr
        assert self.state(replacement)["Status"] == "created"
        result = run(cli + ["rm", *remove_by_id_flags(cid)])
        assert not result.stdout and self.state(replacement)["Status"] == "created"
        self.cleanup(replacement)

        self.check_attachment_signals(cli, pod)

    def check_attachment_signals(self, cli, pod):
        for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGKILL):
            name = f"attach-{sig.name.lower()}"
            token = uuid4().hex
            cid = self.create(cli, self.client_flags(name, pod, token),
                              ["/busybox", "sh", "-c",
                               'trap "exit 41" INT; trap "exit 42" TERM; echo ready; '
                               'for i in $(/busybox seq 1 60); do /busybox sleep 1; done'])
            command = cli + ["start", "--attach", "--sig-proxy=true", cid]
            with tempfile.TemporaryFile() as stdout, tempfile.TemporaryFile() as stderr:
                with subprocess.Popen(command, stdin=subprocess.DEVNULL, stdout=stdout, stderr=stderr,
                                      start_new_session=True) as process:
                    try:
                        deadline = time.monotonic() + 10
                        while time.monotonic() < deadline:
                            if b"ready\n" in os.pread(stdout.fileno(), 4096, 0):
                                break
                            assert process.poll() is None
                            time.sleep(0.05)
                        else:
                            raise AssertionError("attached workload did not publish ready")
                        assert self.recover(token, name, pod)[1]["Running"] and process.poll() is None
                        print(f"Send {sig.name} to attached CLI process group {process.pid}", flush=True)
                        os.killpg(process.pid, sig)
                        status = process.wait(timeout=10)
                        report(command, status, os.pread(stdout.fileno(), 4096, 0),
                               os.pread(stderr.fileno(), 4096, 0))
                        _, after = self.recover(token, name, pod)
                        if sig == signal.SIGKILL:
                            assert status == -sig and after["Running"]
                        else:
                            expected = 41 if sig == signal.SIGINT else 42
                            assert status == expected and after["ExitCode"] == expected
                            assert after["Status"] == "exited"
                    finally:
                        if process.poll() is None:
                            os.killpg(process.pid, signal.SIGKILL)
            self.cleanup(cid)

    def interrupted_request(self, remote, action, command, suffix, *, forward_first, at_gate):
        proxy = self.root / "relay.sock"
        cli = [remote, "--url", f"unix://{proxy}"]
        with gate_request(self.backend, proxy, "DELETE" if action == "rm" else "POST", suffix,
                          forward_first=forward_first) as (reached, release, finished):
            with subprocess.Popen(cli + command, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                                  stderr=subprocess.PIPE, text=True) as process:
                try:
                    assert reached.wait(10), command
                    if forward_first and action == "create":
                        release.set()  # Drop a committed create's response with the client still connected.
                        out, err = process.communicate(timeout=10)
                        assert process.returncode != 0
                        at_gate()
                    else:
                        try:
                            process.communicate(timeout=0.25)
                        except subprocess.TimeoutExpired:
                            process.kill()
                            out, err = process.communicate(timeout=5)
                        else:
                            raise AssertionError("remote client exited before its deadline")
                        at_gate()
                        release.set()
                    report(cli + command, process.returncode, out, err)
                    assert finished.wait(10), command
                finally:
                    if process.poll() is None:
                        process.kill()

    def uncertain(self, remote, pod):
        print("=== Remote response loss and deadlines ===", flush=True)
        for forward_first in (True, False):
            token = uuid4().hex
            name = "uncertain-create"
            flags = self.client_flags(name, pod, token)
            self.interrupted_request(
                remote, "create", ["create", *flags, self.image, "/busybox", "true"],
                "/containers/create", forward_first=forward_first,
                at_gate=lambda: self.recover(token, name, pod, count=1 if forward_first else 0))
            cid, state = self.recover(token, name, pod)
            assert state["Status"] == "created"
            self.cleanup(cid)

        token = uuid4().hex
        for name in ("ambiguous-one", "ambiguous-two"):
            self.create(self.local, self.client_flags(name, pod, token))
        self.recover(token, "ambiguous-one", pod, count=2)

        for forward_first in (False, True):
            token = uuid4().hex
            name = "uncertain-cleanup"
            cid = self.create(self.local, self.client_flags(name, pod, token))
            command = ["container", "rm", *remove_by_id_flags(cid)]
            run([remote, "--url", f"unix://{self.root / 'absent.sock'}", *command], expected=125)
            self.recover(token, name, pod)
            self.interrupted_request(
                remote, "rm", command,
                f"/containers/{cid}", forward_first=forward_first,
                at_gate=lambda: self.recover(token, name, pod, count=0 if forward_first else 1))
            assert self.state(cid) is None

        token = uuid4().hex
        name = "uncertain-start"
        cid = self.create(self.local, self.client_flags(name, pod, token))
        self.interrupted_request(
            remote, "start", ["start", cid], f"/containers/{cid}/start", forward_first=False,
            at_gate=lambda: self.check_running(token, name, pod, False))
        self.check_running(token, name, pod, True)
        self.cleanup(cid)

    def check_running(self, token, name, pod, expected):
        assert self.recover(token, name, pod)[1]["Running"] == expected

    def api_checks(self):
        pod = self.pod("api-old")
        prefix = "/v6.2.1/libpod"
        query = urlencode({"filters": json.dumps({"id": [f"^{pod}$"]})})
        status, _, payload = request(self.backend, "GET", f"{prefix}/pods/json?{query}")
        assert status == 200 and [row["Id"] for row in json.loads(payload)] == [pod]
        self.rm_pod(pod)
        replacement = self.pod(pod)
        status, _, payload = request(self.backend, "GET", f"{prefix}/pods/json?{query}")
        assert status == 200 and not json.loads(payload)
        token = uuid4().hex
        spec = json.dumps({"name": "api-client", "pod": pod, "image": self.image,
                           "labels": self.client_labels(token), "command": ["/busybox", "sleep", "300"],
                           **({"utsns": {"nsmode": "host"}} if self.sandbox else {})})
        status, _, _ = request(self.backend, "POST", f"{prefix}/containers/create", spec,
                               {"Content-Type": "application/json"})
        assert status == 201
        cid, state = self.recover(token, "api-client", replacement)
        assert state["Status"] == "created"
        status, _, _ = request(self.backend, "POST", f"{prefix}/pods/{pod}/restart?{query}")
        assert status == 200 and self.state(cid)["Running"]
        status, _, _ = request(self.backend, "DELETE", f"{prefix}/pods/{pod}?force=true&timeout=1&{query}")
        assert status == 200 and replacement not in self.ids("pod")
        assert self.state(cid) is None


def main():
    if not __debug__:
        raise SystemExit("Run this probe with Python assertions enabled.")
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("busybox", help="static BusyBox")
    parser.add_argument("podman", help="local Podman executable or wrapper")
    parser.add_argument("remote", help="standalone Podman remote executable")
    parser.add_argument("--sandbox", action="store_true", help="use Linux sandbox mount workarounds")
    args = parser.parse_args()
    root = Path(tempfile.mkdtemp(prefix="apc-client-", dir="/tmp")).resolve()
    print(f"Disposable backend {root}", flush=True)
    probe = Probe(root, args.podman, args.sandbox)
    probe.setup(Path(args.busybox).resolve())
    with (root / "service.log").open("w") as log:
        command = probe.local + ["system", "service", "--time", "0", f"unix://{probe.backend}"]
        with subprocess.Popen(command, stdout=log, stderr=log, start_new_session=True) as service:
            try:
                for _ in range(200):
                    if probe.backend.exists():
                        break
                    assert service.poll() is None, root
                    time.sleep(0.05)
                else:
                    raise AssertionError("private Podman socket did not appear")
                remote = [args.remote, "--url", f"unix://{probe.backend}"]
                run(remote + ["version"])
                for cli, mode in ((probe.local, "local"), (remote, "remote")):
                    probe.identity(cli, mode)
                    probe.pod_races(cli, mode)
                    pod = probe.pod(f"{mode}-client")
                    run(probe.local + ["pod", "start", pod])
                    probe.creation(cli, mode, pod)
                    probe.launch(cli, mode, pod)
                    if mode == "remote":
                        probe.uncertain(args.remote, pod)
                    probe.rm_pod(pod)
                probe.api_checks()
            finally:
                service.terminate()
                service.wait(timeout=10)
    run(probe.local + ["image", "rm", probe.image])
    shutil.rmtree(root)
    print("Client lifecycle probe passed.", flush=True)


if __name__ == "__main__":
    main()
