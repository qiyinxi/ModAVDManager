// The manager's light / dark choice (ModAVD/ModAVD#386). The back end keeps it for this Windows user (GET / PUT
// /api/theme, theme.json) because every emulator started from then on colours its title bar by it; this browser profile
// only keeps a copy (modavd.theme) to show the right colours before the back end answers. ?theme= (screenshots) is
// shown and never kept.

export const THEMES = ['system', 'light', 'dark'];

// normalTheme: one of THEMES; anything else is 'system'.
export const normalTheme = (v) => (THEMES.includes(v) ? v : 'system');

// syncTheme asks the back end for the choice. When it has none yet and this profile has one (saved by a manager from
// before the back end kept it), that one is moved over, once. Only 浅色 / 深色 are moved: 'system' is what the back end
// answers anyway while it has none, and the copy reads 'system' after any first load, so moving it would only mark the
// back end as saved and keep a real choice in another profile (there is one per root folder) from ever being moved.
// The answer is the choice to show, or null when the back end cannot be asked (an older back end, not reachable): what
// is shown stays.
//   get(): GET /api/theme -> {preference, saved}; put(p): PUT /api/theme {preference: p} -> the same; local: the copy;
//   picked(): the user picked a theme meanwhile (that pick is being saved, so the old copy must not be moved over it).
export async function syncTheme({ get, put, local, picked = () => false }) {
  let v;
  try { v = await get(); } catch { return null; }
  if (!v || typeof v !== 'object') return null;
  if (!v.saved && (local === 'light' || local === 'dark')) {
    if (picked()) return null;
    try { v = await put(local); } catch { return local; }
    return normalTheme(v && v.preference);
  }
  return normalTheme(v.preference);
}
