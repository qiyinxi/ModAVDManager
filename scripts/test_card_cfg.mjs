import assert from 'node:assert/strict';
import test from 'node:test';

const { cfgText } = await import(new URL('../internal/ui/web/js/format.js', import.meta.url));

const cfg = { memory_mb: 4096, cpu: 4, fps: 30, data_disk_mode: 'auto', data_partition_gb: 256 };

test('the card shows what the data disk takes on the computer', () => {
  assert.equal(cfgText(cfg, { host_bytes: 12.34 * 2 ** 30 }), '4C · 4G · 30 Hz · 占 12.3 GB');
  const manual = { ...cfg, memory_mb: 1536, data_disk_mode: 'manual', data_partition_gb: 64 };
  const space = { host_bytes: 512 * 2 ** 20 };
  assert.equal(cfgText(manual, space), '4C · 1.5G · 30 Hz · 盘 64 GB · 占 512 MB');
  assert.equal(cfgText(manual, space, true), '4 核 CPU · 内存 1.5 GB · 帧率 30 Hz · 数据盘 64 GB · 占用磁盘 512 MB');
});

test('an unknown size is left out, not shown as a dash', () => {
  assert.equal(cfgText(cfg, { host_bytes: -1 }), '4C · 4G · 30 Hz');
  assert.equal(cfgText(cfg, null), '4C · 4G · 30 Hz');
  assert.equal(cfgText(cfg), '4C · 4G · 30 Hz');
  assert.equal(cfgText(cfg, null, true), '4 核 CPU · 内存 4 GB · 帧率 30 Hz');
});
