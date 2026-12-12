import assert from 'node:assert/strict';
import test from 'node:test';
import { bootFraction, bootStage } from '../internal/ui/web/js/bootscreen.js';

test('bridge restart retains progress while the emulator process is gone', () => {
  const instance = { running: false, booted: false, setup_step: 'bridge-restart', setup_progress: 65 };
  assert.equal(bootStage(instance), 'bridge-restart');
  assert.equal(bootFraction(instance), 0.65);
});

test('the bridge step shows the startup task bar, as the overlay does', () => {
  const instance = { running: true, booted: true, setup_step: 'bridge', setup_progress: 70 };
  assert.equal(bootStage(instance), 'bridge');
  assert.equal(bootFraction(instance), 0.7);
});

// ModAVD/ModAVD#383: the start's bar (boot_progress, per mille) from the launch on, the same the overlay and the job show
test('the bar of the start fills launch, Android and the end of the setup too, and only grows with it', () => {
  const looks = [
    { running: false, boot_progress: 50 },
    { running: true, booted: false, boot_progress: 180 },
    { running: true, booted: false, boot_progress: 520 },
    { running: true, booted: true, boot_progress: 610 },
    { running: true, booted: true, setup_step: 'tune', setup_progress: 40, boot_progress: 620 },
    { running: true, booted: true, setup_step: 'boot', boot_progress: 700 },
    { running: false, setup_step: 'bridge-restart', setup_progress: 77, boot_progress: 774 },
  ];
  let last = -1;
  for (const inst of looks) {
    const f = bootFraction(inst);
    assert.ok(f != null, `indeterminate at ${JSON.stringify(inst)}`);
    assert.ok(Math.abs(f - inst.boot_progress / 1000) < 1e-9, `${f} at ${JSON.stringify(inst)}`);
    assert.ok(f > last);
    last = f;
  }
  // the stage still names what is being done
  assert.equal(bootStage(looks[0]), 'launch');
  assert.equal(bootStage(looks[2]), 'android');
  assert.equal(bootStage(looks[4]), 'tune');
  // never full before the instance is ready, never below zero
  assert.equal(bootFraction({ running: true, booted: true, boot_progress: 1000 }), 0.999);
  assert.equal(bootFraction({ running: true, booted: false, boot_progress: -3 }), null);
});

test('without the start bar: the bar is the setup percentage; before the setup says anything it is indeterminate (null)', () => {
  assert.equal(bootFraction(null), null);
  assert.equal(bootFraction({ running: false }), null);
  assert.equal(bootFraction({ running: true, booted: false }), null);
  assert.equal(bootFraction({ running: true, booted: true }), null);
  assert.equal(bootFraction({ running: true, booted: true, setup_step: 'boot', setup_progress: 0 }), null);
  assert.equal(bootFraction({ running: true, booted: true, setup_step: 'vulkan_fix', setup_progress: 0 }), 0);
  assert.ok(Math.abs(bootFraction({ running: true, booted: true, setup_step: 'tune', setup_progress: 40 }) - 0.4) < 1e-9);
  assert.equal(bootFraction({ running: true, booted: true, setup_step: 'sdcard', setup_progress: 500 }), 1);
  assert.equal(bootFraction({ running: true, booted: true, setup_step: 'ime', setup_progress: -5 }), 0);
});

test('the stage is what the overlay says', () => {
  assert.equal(bootStage({ running: false }), 'launch');
  assert.equal(bootStage({ running: true, booted: false }), 'android');
  assert.equal(bootStage({ running: true, booted: true, setup_step: 'ime' }), 'ime');
  assert.equal(bootStage({ running: true, booted: true }), 'boot');
});
