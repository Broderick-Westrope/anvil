// Renders every frame of every idea in a gallery built from
// assets/gallery-template.html and reports problems: drawing outside the
// grid, unknown colour tokens (often a { or } in mock text) and exceptions.
// Usage: node check-gallery.js <gallery.html>
'use strict';
const fs = require('fs');
const vm = require('vm');

const file = process.argv[2];
if (!file) { console.error('usage: node check-gallery.js <gallery.html>'); process.exit(2); }
const html = fs.readFileSync(file, 'utf8');
const script = (html.match(/<script>([\s\S]*)<\/script>/) || [])[1];
if (!script || !script.includes('/* ===== page ===== */')) { console.error(file + ': no gallery script found'); process.exit(2); }

const problems = [];
const context = { console: { warn: (...a) => problems.push(a.join(' ')), log: console.log } };
vm.createContext(context);
vm.runInContext(script.split('/* ===== page ===== */')[0] + '\n;globalThis.__ideas = I; globalThis.__Grid = Grid; globalThis.__groups = GROUPS; globalThis.__gallery = GALLERY;', context);

const ideas = context.__ideas, Grid = context.__Grid;
const ids = new Set(), groups = new Set(context.__groups.map(g => g[0]));
for (const c of ideas) {
  if (ids.has(c.id)) problems.push(c.id + ': duplicate id');
  ids.add(c.id);
  if (!groups.has(c.grp)) problems.push(c.id + ': unknown group ' + c.grp);
  for (const k of ['name', 'pitch', 'why', 'effort', 'keys', 'frames', 'draw']) if (!c[k]) problems.push(c.id + ': missing ' + k);
  for (let f = 0; f < (c.frames || []).length; f++) {
    const g = new Grid(c.w, c.h, c.id + ':' + f);
    try { c.draw(g, f); g.html(); } catch (e) { problems.push(c.id + ':' + f + ' threw ' + e.message); }
  }
}
for (const r of context.__gallery.ranked) for (const id of r[1]) if (!ids.has(id)) problems.push('ranked: unknown id ' + id);
for (const id of context.__gallery.quick) if (!ids.has(id)) problems.push('quick: unknown id ' + id);

for (const p of problems) console.log(p);
console.log(ideas.length + ' ideas, ' + problems.length + ' problems');
process.exit(problems.length ? 1 : 0);
