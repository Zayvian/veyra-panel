"""install-node.sh's BBR step: on once, persisted once, and never a failed install."""
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

ROOT_DIR = Path(__file__).resolve().parents[1]
INSTALLER = ROOT_DIR / "node/deploy/install-node.sh"


def bbr_step():
    """The installer's BBR section, from its banner to the next one."""
    text = INSTALLER.read_text()
    start = text.index("# ───────────────────────────────── bbr")
    end = text.index("# ──────────────────────────────── build")
    return text[start:end]


class BbrStep(unittest.TestCase):
    def run_step(self, cc="cubic", qdisc="fq_codel", available="reno cubic bbr",
                 virt="none", kernel="6.1.0-18-amd64", sysctl_ok=True, sysctl_conf="", own_conf=None):
        sandbox = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, sandbox)
        proc, bins, etc = sandbox / "proc", sandbox / "bin", sandbox / "etc"
        (proc / "net/ipv4").mkdir(parents=True)
        (proc / "net/core").mkdir(parents=True)
        bins.mkdir()
        (etc / "sysctl.d").mkdir(parents=True)
        (etc / "sysctl.conf").write_text(sysctl_conf)
        if own_conf is not None:
            (etc / "sysctl.d/99-veyra-bbr.conf").write_text(own_conf)
        (proc / "net/ipv4/tcp_congestion_control").write_text(cc + "\n")
        (proc / "net/core/default_qdisc").write_text(qdisc + "\n")
        (proc / "net/ipv4/tcp_available_congestion_control").write_text(available + "\n")
        log = sandbox / "log"

        def tool(name, body):
            (bins / name).write_text("#!/bin/sh\n" + body)
            (bins / name).chmod(0o755)

        # Exits non-zero for "none", like the real one.
        tool("systemd-detect-virt",
             f'echo {virt}\n[ "{virt}" != none ]\n' if virt is not None else "exit 1\n")
        tool("uname", f"echo {kernel}\n")
        tool("modprobe", f'echo "modprobe $*" >> {log}\n')
        if sysctl_ok:
            # sysctl -q -w key=value writes the matching /proc/sys file.
            tool("sysctl", f'''echo "sysctl $*" >> {log}
for a; do case "$a" in *=*)
    k=${{a%%=*}}; v=${{a#*=}}
    printf '%s\\n' "$v" > "{proc}/$(echo "$k" | tr . /)" ;;
esac; done
''')
        else:
            tool("sysctl", f'echo "sysctl $*" >> {log}\necho "permission denied" >&2\nexit 255\n')

        script = f'''
set -euo pipefail
say() {{ echo "say: $*"; }}
ok() {{ echo "ok: $*"; }}
warn() {{ echo "warn: $*"; }}
die() {{ echo "die: $*"; exit 3; }}
BBR_CONF="{etc}/sysctl.d/99-veyra-bbr.conf"; PROC_SYS="{proc}"; SYSCTL_MAIN="{etc}/sysctl.conf"
{bbr_step()}
echo DONE
'''
        for name in ("cat", "grep", "cut", "tr", "mkdir", "dirname", "printf", "echo", "sh"):
            found = shutil.which(name)
            if found and not (bins / name).exists():
                (bins / name).symlink_to(found)
        env = dict(os.environ, PATH=str(bins))
        result = subprocess.run([shutil.which("bash"), "-c", script], env=env,
                                capture_output=True, text=True, timeout=15)
        out = result.stdout + result.stderr
        self.assertEqual(result.returncode, 0, out)
        self.assertIn("DONE", result.stdout, out)
        conf = etc / "sysctl.d/99-veyra-bbr.conf"
        return (out, conf.read_text() if conf.exists() else None,
                (proc / "net/ipv4/tcp_congestion_control").read_text().strip(),
                (proc / "net/core/default_qdisc").read_text().strip(),
                log.read_text() if log.exists() else "")

    def test_enables_and_persists(self):
        out, conf, cc, qdisc, _ = self.run_step()
        self.assertEqual((cc, qdisc), ("bbr", "fq"))
        self.assertIn("net.ipv4.tcp_congestion_control=bbr", conf)
        self.assertIn("net.core.default_qdisc=fq", conf)
        self.assertIn("ok: BBR enabled (was cubic)", out)

    def test_already_on_and_persisted_is_left_alone(self):
        out, conf, _, _, log = self.run_step(
            cc="bbr", qdisc="fq",
            sysctl_conf="net.core.default_qdisc=fq\nnet.ipv4.tcp_congestion_control = bbr\n")
        self.assertIn("ok: BBR already enabled", out)
        self.assertIsNone(conf)
        self.assertNotIn("sysctl", log)

    def test_already_on_but_not_persisted_writes_the_file(self):
        out, conf, _, _, log = self.run_step(cc="bbr", qdisc="fq")
        self.assertIn("persisted", out)
        self.assertIn("tcp_congestion_control=bbr", conf)
        self.assertNotIn("sysctl", log)

    def test_rerun_is_idempotent(self):
        first, conf, _, _, _ = self.run_step()
        out, again, _, _, log = self.run_step(cc="bbr", qdisc="fq", own_conf=conf)
        self.assertEqual(again, conf)
        self.assertIn("ok: BBR already enabled", out)
        self.assertNotIn("persisted", out)
        self.assertNotIn("sysctl", log)

    def test_container_only_warns(self):
        for virt in ("podman", "lxc", "openvz"):
            out, conf, cc, _, log = self.run_step(virt=virt)
            self.assertIn(f"warn: this host is a container ({virt})", out)
            self.assertIsNone(conf)
            self.assertEqual(cc, "cubic")
            self.assertNotIn("sysctl", log)

    def test_container_already_on_writes_nothing(self):
        out, conf, _, _, _ = self.run_step(virt="podman", cc="bbr", qdisc="fq")
        self.assertIn("ok: BBR already enabled", out)
        self.assertIsNone(conf)

    def test_old_kernel_only_warns(self):
        for kernel in ("3.10.0-1160.el7.x86_64", "4.4.0-210-generic", "4.8.17"):
            out, conf, cc, _, _ = self.run_step(kernel=kernel)
            self.assertIn("older than 4.9", out)
            self.assertIsNone(conf)
            self.assertEqual(cc, "cubic")

    def test_kernel_4_9_is_enough(self):
        out, conf, cc, _, _ = self.run_step(kernel="4.9.0-19-amd64")
        self.assertEqual(cc, "bbr")

    def test_no_bbr_module_only_warns(self):
        out, conf, cc, _, _ = self.run_step(available="reno cubic")
        self.assertIn("offers no BBR", out)
        self.assertIsNone(conf)

    def test_sysctl_refused_only_warns_and_writes_nothing(self):
        out, conf, cc, _, _ = self.run_step(sysctl_ok=False)
        self.assertIn("could not enable BBR", out)
        self.assertIsNone(conf)
        self.assertEqual(cc, "cubic")


if __name__ == "__main__":
    unittest.main()
