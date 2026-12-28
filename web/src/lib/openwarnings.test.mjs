import test from 'node:test';
import assert from 'node:assert/strict';
import {
  canManageOpenWarnings,
  canRefreshOpenWarnings,
  customBaseUrlLabel,
  formatOpenWarningsCount,
  formatOpenWarningsTimestamp,
  openWarningsStatusLabel,
  parseNoticeBlocks,
  parseNoticeSegments,
  taxonomySourceLabel
} from './openwarnings.mjs';

test('OpenWarnings controls require strict instance admin, not family admin or member grants', () => {
  const instanceAdmin = { role: 'member', is_instance_admin: true };
  const familyAdmin = { role: 'admin', is_instance_admin: false };
  const familyAdminMissingGrant = { role: 'admin' };
  const member = { role: 'member', is_instance_admin: false };

  assert.equal(canManageOpenWarnings(instanceAdmin), true);
  assert.equal(canManageOpenWarnings(familyAdmin), false);
  assert.equal(canManageOpenWarnings(familyAdminMissingGrant), false);
  assert.equal(canManageOpenWarnings(member), false);
  assert.equal(canManageOpenWarnings({ is_instance_admin: 'true' }), false);
  assert.equal(canManageOpenWarnings(null), false);

  assert.equal(canRefreshOpenWarnings({ syncing: false, enrichment_disabled: false }, instanceAdmin, false), true);
  assert.equal(canRefreshOpenWarnings({ syncing: false, enrichment_disabled: false }, familyAdmin, false), false);
  assert.equal(canRefreshOpenWarnings({ syncing: false, enrichment_disabled: false }, member, false), false);
  assert.equal(canRefreshOpenWarnings({ syncing: true, enrichment_disabled: false }, instanceAdmin, false), false);
  assert.equal(canRefreshOpenWarnings({ syncing: false, enrichment_disabled: true }, instanceAdmin, false), false);
  assert.equal(canRefreshOpenWarnings({ syncing: false, enrichment_disabled: false }, instanceAdmin, true), false);
});

test('status, taxonomy source, count, timestamp, and mirror formatters handle normal and missing values', () => {
  assert.equal(openWarningsStatusLabel(null), '');
  assert.equal(openWarningsStatusLabel({ syncing: true, installed: false, enabled: true }), 'Syncing dataset…');
  assert.equal(openWarningsStatusLabel({ enrichment_disabled: true, installed: false, enabled: true }), 'Disabled by server configuration');
  assert.equal(openWarningsStatusLabel({ installed: false, enabled: true }), 'Not installed yet');
  assert.equal(openWarningsStatusLabel({ installed: false, enabled: false }), 'Not installed (sync paused)');
  assert.equal(openWarningsStatusLabel({ installed: true, enabled: true, version: 'v2026.01' }), 'Installed · v2026.01');
  assert.equal(openWarningsStatusLabel({ installed: true, enabled: false, version: 'v2026.01' }), 'Installed · v2026.01 (sync paused)');

  assert.equal(taxonomySourceLabel('dataset'), 'Local dataset');
  assert.equal(taxonomySourceLabel('embedded'), 'Embedded fallback');
  assert.equal(taxonomySourceLabel(''), 'Unknown');

  assert.equal(formatOpenWarningsCount(12345), '12,345');
  assert.equal(formatOpenWarningsCount(0), '0');
  assert.equal(formatOpenWarningsCount(-1), '—');
  assert.equal(formatOpenWarningsCount(null), '—');
  assert.equal(formatOpenWarningsCount(''), '—');

  assert.equal(formatOpenWarningsTimestamp(''), '');
  assert.equal(formatOpenWarningsTimestamp(null), '');
  assert.equal(formatOpenWarningsTimestamp(0), '');
  assert.equal(formatOpenWarningsTimestamp('not-a-date'), 'not-a-date');
  assert.match(
    formatOpenWarningsTimestamp('2026-03-10T15:45:00Z', { locale: 'en-US', timeZone: 'UTC' }),
    /Mar 10, 2026/
  );
  assert.match(
    formatOpenWarningsTimestamp(Date.UTC(2026, 2, 10, 15, 45), { locale: 'en-US', timeZone: 'UTC' }),
    /Mar 10, 2026/
  );

  assert.equal(customBaseUrlLabel(false), '');
  assert.equal(customBaseUrlLabel(''), '');
  assert.equal(customBaseUrlLabel(true), 'Custom mirror configured');
  assert.equal(customBaseUrlLabel('https://mirror.lan/ow'), 'Custom mirror: https://mirror.lan/ow');
});

test('parseNoticeSegments parses safe http(s) links, rejects unsafe schemes, and keeps HTML as inert text', () => {
  assert.deepEqual(
    parseNoticeSegments('Data from [OpenWarnings](https://openwarnings.org) and (https://en.wikipedia.org/wiki/Foo_(bar)).'),
    [
      { type: 'text', text: 'Data from ' },
      { type: 'link', text: 'OpenWarnings', href: 'https://openwarnings.org' },
      { type: 'text', text: ' and (' },
      { type: 'link', text: 'https://en.wikipedia.org/wiki/Foo_(bar)', href: 'https://en.wikipedia.org/wiki/Foo_(bar)' },
      { type: 'text', text: ').' }
    ]
  );

  // Unsafe schemes are downgraded to inert text with no href.
  const unsafe = parseNoticeSegments(
    'Bad [click](javascript:alert(1)), [img](data:text/html,<script>alert(1)</script>), and [vb](vbscript:msgbox(1)).'
  );
  assert.equal(unsafe.some((s) => s.type === 'link'), false);
  assert.deepEqual(unsafe, [{ type: 'text', text: 'Bad click, img, and vb.' }]);

  // Raw HTML and javascript:https:// remain plain text.
  const html = parseNoticeSegments('<script>alert(1)</script> javascript:https://evil.example');
  assert.equal(html.some((s) => s.type === 'link'), false);
  assert.deepEqual(html, [{ type: 'text', text: '<script>alert(1)</script> javascript:https://evil.example' }]);

  // Markdown blocks classify headings, list items, and paragraphs while skipping blanks.
  assert.deepEqual(
    parseNoticeBlocks('# Attribution\n\n- [CC BY-SA](https://creativecommons.org/licenses/by-sa/4.0/)\n\nSee https://openwarnings.org.'),
    [
      { kind: 'heading', segments: [{ type: 'text', text: 'Attribution' }] },
      { kind: 'item', segments: [{ type: 'link', text: 'CC BY-SA', href: 'https://creativecommons.org/licenses/by-sa/4.0/' }] },
      {
        kind: 'paragraph',
        segments: [
          { type: 'text', text: 'See ' },
          { type: 'link', text: 'https://openwarnings.org', href: 'https://openwarnings.org' },
          { type: 'text', text: '.' }
        ]
      }
    ]
  );
  assert.deepEqual(parseNoticeBlocks(null), []);
});
