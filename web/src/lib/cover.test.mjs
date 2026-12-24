import test from 'node:test';
import assert from 'node:assert/strict';
import { isSafeCoverUrl } from './cover.mjs';

test('isSafeCoverUrl accepts only /api/v1/ paths and https URLs', () => {
  assert.equal(isSafeCoverUrl('/api/v1/covers/abc'), true);
  assert.equal(isSafeCoverUrl('https://covers.openlibrary.org/b/id/1-L.jpg'), true);
  for (const bad of ['', undefined, 'http://example.com/a.jpg', 'javascript:alert(1)', 'data:image/png;base64,AA', '//evil.com/a.jpg', '/other/x', '/api/v1/../users', '/api/v1\\x']) {
    assert.equal(isSafeCoverUrl(bad), false, String(bad));
  }
});
