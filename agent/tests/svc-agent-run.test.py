#!/usr/bin/env python3
"""Host-side behavioral checks for the OpenClaw s6 run script (no container)."""
import os
import pathlib
import signal
import subprocess
import tempfile
import time
import unittest

RUN = pathlib.Path(__file__).resolve().parents[1] / 'openclaw/rootfs/etc/s6-overlay/s6-rc.d/svc-agent/run'

class StartupTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.dir = pathlib.Path(self.tmp.name)
        self.calls = self.dir / 'calls'
        self.log = self.dir / 'agent.log'
        shim = self.dir / 'shim'
        shim.write_text('#!/bin/bash\necho shim >> "$CALLS"\ncat >/dev/null\nexit "${SHIM_STATUS:-0}"\n')
        shim.chmod(0o755)
        binary = self.dir / 's6-setuidgid'
        binary.write_text('''#!/bin/bash
shift
if [ "$2" = --version ]; then exit 0; fi
if [ "$2" = gateway ]; then
  echo gateway >> "$CALLS"
  echo $$ > "$CALLS.pid"
  if read -r -t 0.3 value; then echo unexpected-input >> "$CALLS"; elif [ $? -ne 142 ]; then echo stdin-eof >> "$CALLS"; fi
  echo ready >> "$CALLS"
  if [ "${GATEWAY_EXIT:-}" ]; then exit "$GATEWAY_EXIT"; fi
  exec sleep 60
fi
echo "config $*" >> "$CALLS"
case "$*" in *--batch-json*) exit "${BATCH_STATUS:-0}";; esac
''')
        binary.chmod(0o755)
        script = RUN.read_text().replace('/opt/claworc/shim/configure-llm', str(shim)).replace('/var/log/claworc/agent.log', str(self.log))
        self.script = self.dir / 'run'
        self.script.write_text(script)
        self.env = {**os.environ, 'PATH': str(self.dir) + ':' + os.environ['PATH'], 'CALLS': str(self.calls), 'HOME': str(self.dir)}
        for name in ('CLAWORC_INITIAL_LLM_CONFIG', 'OPENCLAW_INITIAL_CONFIG_BATCH', 'OPENCLAW_INITIAL_PROVIDERS', 'OPENCLAW_INITIAL_MODELS', 'OPENCLAW_INITIAL_SLACK', 'OPENCLAW_INITIAL_DISCORD', 'OPENCLAW_INITIAL_BRAVE_PLUGIN', 'OPENCLAW_INITIAL_CONTEXT_ENGINE_PLUGIN', 'CLAWORC_INSTANCE_ID', 'CLAWORC_AGENT_TOKEN', 'OPENCLAW_GATEWAY_TOKEN'):
            self.env.pop(name, None)

    def start(self, **env):
        return subprocess.Popen(['bash', str(self.script)], env={**self.env, **env}, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, start_new_session=True)

    def wait_ready(self, proc):
        for _ in range(100):
            if self.calls.exists() and 'ready' in self.calls.read_text(): return
            if proc.poll() is not None: self.fail(f'exited early: {proc.communicate()[1]!r}')
            time.sleep(.03)
        self.fail('gateway did not become ready')

    def test_generic_precedence_and_termination(self):
        proc = self.start(CLAWORC_INITIAL_LLM_CONFIG='{}', OPENCLAW_INITIAL_CONFIG_BATCH='batch', OPENCLAW_INITIAL_PROVIDERS='providers', OPENCLAW_INITIAL_MODELS='models')
        try:
            self.wait_ready(proc)
            calls = self.calls.read_text()
            self.assertEqual(calls.count('shim\n'), 1)
            self.assertNotIn('--batch-json', calls)
            self.assertNotIn('models.providers', calls)
            self.assertNotIn('stdin-eof', calls)
            proc.send_signal(signal.SIGTERM)
            proc.wait(timeout=3)
            pid = int(pathlib.Path(str(self.calls) + ".pid").read_text())
            with self.assertRaises(ProcessLookupError): os.kill(pid, 0)
        finally:
            os.killpg(proc.pid, signal.SIGKILL) if proc.poll() is None else None
            proc.communicate()

    def test_failed_generic_does_not_fall_back_or_start(self):
        proc = self.start(CLAWORC_INITIAL_LLM_CONFIG='{}', SHIM_STATUS='1', OPENCLAW_INITIAL_CONFIG_BATCH='batch')
        proc.communicate(timeout=3)
        self.assertNotEqual(proc.returncode, 0)
        calls = self.calls.read_text()
        self.assertNotIn('--batch-json', calls)
        self.assertNotIn('gateway', calls.splitlines())

    def test_batch_precedence_and_gateway_exit(self):
        proc = self.start(OPENCLAW_INITIAL_CONFIG_BATCH='batch', OPENCLAW_INITIAL_PROVIDERS='providers', OPENCLAW_INITIAL_MODELS='models', GATEWAY_EXIT='7')
        proc.communicate(timeout=3)
        self.assertEqual(proc.returncode, 7)
        calls = self.calls.read_text()
        self.assertEqual(calls.count('--batch-json'), 1)
        self.assertNotIn('models.providers', calls)
        self.assertNotIn('stdin-eof', calls)

    def test_failed_batch_does_not_start(self):
        proc = self.start(OPENCLAW_INITIAL_CONFIG_BATCH='batch', BATCH_STATUS='1')
        proc.communicate(timeout=3)
        self.assertNotEqual(proc.returncode, 0)
        self.assertNotIn('gateway', self.calls.read_text().splitlines())

if __name__ == '__main__': unittest.main()
