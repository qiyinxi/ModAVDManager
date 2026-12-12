import assert from 'node:assert/strict';
import test from 'node:test';

const { syncTheme, normalTheme } = await import(new URL('../internal/ui/web/js/theme.js', import.meta.url));

// A back end in memory: what GET / PUT /api/theme answer, and the PUTs it got.
function backEnd(saved, { down = false, putFails = false } = {}) {
  const puts = [];
  return {
    puts,
    get: async () => {
      if (down) throw new Error('HTTP 404');
      return { preference: saved || 'system', saved: !!saved };
    },
    put: async (p) => {
      puts.push(p);
      if (putFails) throw new Error('HTTP 500');
      saved = p;
      return { preference: p, saved: true };
    },
  };
}

test('the back end choice wins over this profile copy', async () => {
  const b = backEnd('dark');
  assert.equal(await syncTheme({ ...b, local: 'light' }), 'dark');
  assert.deepEqual(b.puts, []);
});

test('an old choice of this profile is moved over once when the back end has none', async () => {
  const b = backEnd(null);
  assert.equal(await syncTheme({ ...b, local: 'light' }), 'light');
  assert.deepEqual(b.puts, ['light']);
  // the next start finds it saved: nothing moved again, even if the copy differs
  assert.equal(await syncTheme({ ...b, local: 'dark' }), 'light');
  assert.deepEqual(b.puts, ['light']);
});

test('a pick made while the back end was asked is not overwritten by the old copy', async () => {
  const b = backEnd(null);
  assert.equal(await syncTheme({ ...b, local: 'light', picked: () => true }), null);
  assert.deepEqual(b.puts, []);
});

test('nothing anywhere: system, nothing written', async () => {
  // 'system' in the copy is no choice to move: the page writes it there on any first load, and moving it would mark the
  // back end as saved, so a 浅色 / 深色 kept in another profile could never be moved afterwards
  for (const local of [null, '', 'blue', 'system']) {
    const b = backEnd(null);
    assert.equal(await syncTheme({ ...b, local }), 'system');
    assert.deepEqual(b.puts, [], String(local));
  }
});

test('a first load in one profile does not block moving a real choice from another', async () => {
  const b = backEnd(null);
  assert.equal(await syncTheme({ ...b, local: null }), 'system'); // the page now copies 'system'
  assert.equal(await syncTheme({ ...b, local: 'system' }), 'system'); // reloaded
  assert.deepEqual(b.puts, []);
  assert.equal(await syncTheme({ ...b, local: 'dark' }), 'dark'); // the other profile, with an old choice
  assert.deepEqual(b.puts, ['dark']);
});

test('a back end that cannot be asked leaves what is shown', async () => {
  assert.equal(await syncTheme({ ...backEnd(null, { down: true }), local: 'dark' }), null);
  // the move failed: this profile's choice is still shown
  const b = backEnd(null, { putFails: true });
  assert.equal(await syncTheme({ ...b, local: 'dark' }), 'dark');
  assert.deepEqual(b.puts, ['dark']);
});

test('unknown answers read as system', async () => {
  assert.equal(await syncTheme({ get: async () => ({ preference: 'blue', saved: true }), put: async () => assert.fail('put'), local: 'dark' }), 'system');
  assert.equal(await syncTheme({ get: async () => 'nonsense', put: async () => assert.fail('put'), local: 'dark' }), null);
  assert.deepEqual(['light', 'dark', 'system', 'x', undefined].map(normalTheme), ['light', 'dark', 'system', 'system', 'system']);
});
