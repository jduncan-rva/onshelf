import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { canManageInstanceAdmins } from './instanceAdmins.mjs';
import {
  apiKeyCreatedLabel,
  apiKeyUsageLabel,
  buildCreateUserPayload,
  DEFAULT_HOUSEHOLD_ROLE,
  familyNameLabel,
  formatDay,
  HOUSEHOLD_ROLE_OPTIONS,
  settingsPermissions
} from './settings.mjs';

const readSrc = (rel) => readFileSync(new URL(`../${rel}`, import.meta.url), 'utf8');
const usedAt = Date.UTC(2026, 11, 20, 12, 0, 0);

test('apiKeyUsageLabel shows the last-used date when last_used_at is present', () => {
  assert.equal(apiKeyUsageLabel(usedAt), `Last used ${formatDay(usedAt)}`);
});

test('apiKeyUsageLabel reports Never used when last_used_at is omitted or zero', () => {
  assert.equal(apiKeyUsageLabel(undefined), 'Never used');
  assert.equal(apiKeyUsageLabel(0), 'Never used');
});

test('apiKeyCreatedLabel prefixes the creation date', () => {
  assert.equal(apiKeyCreatedLabel(usedAt), `Created ${formatDay(usedAt)}`);
});

test('settings permissions separate backfill from provider editing', () => {
  assert.deepEqual(settingsPermissions({ role: 'admin', is_instance_admin: true }), { household: true, instance: true, providers: true });
  assert.deepEqual(settingsPermissions({ role: 'admin' }), { household: true, instance: false, providers: false });
  assert.deepEqual(settingsPermissions({ role: 'member', is_instance_admin: true }), { household: false, instance: true, providers: false });
  assert.deepEqual(settingsPermissions({ role: 'admin', is_instance_admin: 'true' }), { household: true, instance: false, providers: false });
  assert.deepEqual(settingsPermissions({ role: 'member' }), { household: false, instance: false, providers: false });
});

test('familyNameLabel trims nonblank names and collapses blank or missing values', () => {
  assert.equal(familyNameLabel('Duncan Family'), 'Duncan Family');
  assert.equal(familyNameLabel('  Duncan Family  '), 'Duncan Family');
  assert.equal(familyNameLabel(''), '');
  assert.equal(familyNameLabel('   '), '');
  assert.equal(familyNameLabel(undefined), '');
  assert.equal(familyNameLabel(null), '');
});

test('HOUSEHOLD_ROLE_OPTIONS offers only Member and Family admin defaulting to member', () => {
  assert.equal(DEFAULT_HOUSEHOLD_ROLE, 'member');
  assert.deepEqual(HOUSEHOLD_ROLE_OPTIONS, [
    { value: 'member', label: 'Member' },
    { value: 'admin', label: 'Family admin' }
  ]);
  assert.equal(HOUSEHOLD_ROLE_OPTIONS.some((o) => o.value === 'instance_admin'), false);
});

test('buildCreateUserPayload builds POST /api/v1/users payloads for member and admin and rejects instance_admin', () => {
  assert.deepEqual(
    buildCreateUserPayload({
      email: 'sam@example.com',
      displayName: 'Sam',
      password: 'correct-horse-battery'
    }),
    {
      email: 'sam@example.com',
      display_name: 'Sam',
      password: 'correct-horse-battery',
      role: 'member'
    }
  );
  assert.deepEqual(
    buildCreateUserPayload({
      email: 'pat@example.com',
      displayName: 'Pat',
      password: 'correct-horse-battery',
      role: 'admin'
    }),
    {
      email: 'pat@example.com',
      display_name: 'Pat',
      password: 'correct-horse-battery',
      role: 'admin'
    }
  );
  assert.throws(
    () =>
      buildCreateUserPayload({
        email: 'bad@example.com',
        displayName: 'Bad',
        password: 'correct-horse-battery',
        role: 'instance_admin'
      }),
    /member or admin/
  );
});

test('User interface declares the four required family identity fields', () => {
  const types = readSrc('lib/types.ts');
  const match = types.match(/export interface User \{[\s\S]*?\n\}/);
  assert.ok(match, 'User interface not found');
  const body = match[0];
  assert.equal(body.match(/^\s*family_id:\s*string;/gm)?.length, 1, 'User must declare family_id exactly once');
  assert.match(body, /^\s*family_name:\s*string;/m);
  assert.match(body, /^\s*is_instance_admin:\s*boolean;/m);
  assert.match(body, /^\s*allow_instance_admin_roles:\s*boolean;/m);
});

test('SettingsView wires family context, role selector, reset-on-success, and excludes instance_admin', () => {
  const settings = readSrc('components/SettingsView.svelte');
  assert.doesNotMatch(settings, /instance_admin/);
  assert.match(settings, /familyName = \$derived\(familyNameLabel\(user\.family_name\)\)/);
  assert.match(settings, /\{#if familyName\} · \{familyName\}\{\/if\}/);
  assert.match(settings, /let newRole = \$state<'member' \| 'admin'>\(DEFAULT_HOUSEHOLD_ROLE\)/);
  assert.match(settings, /<label for="member-role" class="field-label">Role<\/label>/);
  assert.match(settings, /<select id="member-role" bind:value=\{newRole\} class="input-field mt-1 w-full">/);
  assert.match(settings, /#each HOUSEHOLD_ROLE_OPTIONS as option \(option\.value\)/);
  assert.match(
    settings,
    /buildCreateUserPayload\(\{ email: newEmail, displayName: newName, password: newPass, role: newRole \}\)[\s\S]*?newRole = DEFAULT_HOUSEHOLD_ROLE;[\s\S]*?catch \(err\) \{\s*error =/
  );
});

test('Instance placement mounts family and grant panels only inside the guarded Instance branch', () => {
  const settings = readSrc('components/SettingsView.svelte');
  const branch = settings.indexOf("{:else if section === 'instance' && permissions.instance}");
  const providers = settings.indexOf('{#if permissions.providers}', branch);
  assert.ok(branch > 0 && providers > branch, 'Instance branch not found');
  const body = settings.slice(branch, providers);
  assert.match(body, /<VersionSettings \/>/);
  assert.match(body, /<FamiliesSettings \{user\} onChanged=\{handleFamilyChanged\} \/>/);
  assert.match(body, /\{#if canManageInstanceAdmins\(user\)\}\s*<InstanceAdminsSettings \{user\} revision=\{grantsRevision\} onSelfRevoke=\{handleSelfRevoke\} \/>/);
  assert.equal(settings.match(/<FamiliesSettings/g).length, 1);
  assert.equal(settings.match(/<InstanceAdminsSettings/g).length, 1);
});

test('instance admin grant gate requires both flags to be strictly true and keeps the provider gate unchanged', () => {
  const settings = readSrc('components/SettingsView.svelte');
  assert.match(settings, /import \{ canManageInstanceAdmins \} from '\.\.\/lib\/instanceAdmins\.mjs';/);
  assert.match(settings, /\{:else if section === 'instance' && permissions\.instance\}[\s\S]*?\{#if permissions\.providers\}\s*<LlmSettings \/>/);
  assert.equal(settingsPermissions({ role: 'admin', is_instance_admin: true }).providers, true);
  assert.equal(settingsPermissions({ role: 'member', is_instance_admin: true }).providers, false);
  assert.equal(canManageInstanceAdmins({ is_instance_admin: true, allow_instance_admin_roles: true }), true);
  assert.equal(canManageInstanceAdmins({ is_instance_admin: true, allow_instance_admin_roles: 'true' }), false);
  assert.equal(canManageInstanceAdmins({ is_instance_admin: true, allow_instance_admin_roles: false }), false);
});

test('family changes bump the grants revision and reload only for caller-family or self-revoke changes', () => {
  const settings = readSrc('components/SettingsView.svelte');
  assert.match(settings, /let grantsRevision = \$state\(0\);/);
  assert.match(settings, /function handleFamilyChanged\(refreshSession: boolean\) \{\s*grantsRevision \+= 1;\s*if \(refreshSession\) window\.location\.reload\(\);\s*\}/);
  assert.match(settings, /function handleSelfRevoke\(\) \{\s*window\.location\.reload\(\);\s*\}/);
});
