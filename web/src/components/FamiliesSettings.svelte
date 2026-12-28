<script lang="ts">
  import { api } from '../lib/api';
  import { confirmer, feedback } from '../lib/feedback.mjs';
  import {
    FAMILY_ROLES, normalizeFamilies, isDeleting, statusLabel, nextStatus, formatFamilyDate,
    buildCreatePayload, createFormError, conflictMessage, affectsCaller
  } from '../lib/families.mjs';
  import type { User } from '../lib/types';

  interface Family { id: string; name: string; status: 'active' | 'suspended' | 'deleting'; created_at: number; updated_at: number; }

  let { user, onChanged }: { user: User; onChanged: (refreshSession: boolean) => void } = $props();

  let families = $state<Family[] | null>(null);
  let loadError = $state('');
  let pendingId = $state('');
  let rowError = $state<Record<string, string>>({});
  let editingId = $state('');
  let editName = $state('');
  let creating = $state(false);
  let createError = $state('');
  let form = $state({ name: '', display_name: '', email: '', password: '', role: 'family_admin' });

  const allowRoles = $derived(user.allow_instance_admin_roles === true);

  async function load() {
    try {
      families = normalizeFamilies(await api<unknown>('/api/v1/families'));
      loadError = '';
    } catch (err) {
      loadError = err instanceof Error ? err.message : 'Could not load families';
    }
  }

  function setRowError(id: string, msg: string) {
    rowError = { ...rowError, [id]: msg };
  }

  async function patch(family: Family, body: Record<string, string>, done: string) {
    if (pendingId) return false;
    pendingId = family.id;
    setRowError(family.id, '');
    try {
      await api(`/api/v1/families/${encodeURIComponent(family.id)}`, { method: 'PATCH', body: JSON.stringify(body) });
      feedback.success(done);
      onChanged(affectsCaller(user, family));
      await load();
      return true;
    } catch (err) {
      setRowError(family.id, conflictMessage(err, 'Could not update the family'));
      return false;
    } finally {
      pendingId = '';
    }
  }

  async function saveRename(family: Family) {
    const name = editName.trim();
    if (!name) { setRowError(family.id, 'Enter a family name.'); return; }
    if (await patch(family, { name }, 'Family renamed')) editingId = '';
  }

  function toggle(family: Family) {
    const status = nextStatus(family);
    if (!status) return;
    void patch(family, { status }, status === 'active' ? 'Family reactivated' : 'Family suspended');
  }

  function remove(family: Family, trigger: HTMLElement) {
    confirmer.ask({
      title: `Delete ${family.name}?`,
      message: affectsCaller(user, family)
        ? 'This is your own family. Its books, accounts and data are permanently removed and you will be signed out. This cannot be undone.'
        : 'Its books, accounts and data are permanently removed. This cannot be undone.',
      confirmLabel: 'Delete family',
      trigger,
      run: async () => {
        try {
          await api(`/api/v1/families/${encodeURIComponent(family.id)}`, { method: 'DELETE' });
        } catch (err) {
          // A failed delete may have left the family `deleting`; show the server's real status.
          await load();
          throw new Error(conflictMessage(err, 'Could not delete the family'));
        }
        feedback.success('Family deleted');
        onChanged(affectsCaller(user, family));
        await load();
      }
    });
  }

  async function create(e: SubmitEvent) {
    e.preventDefault();
    if (creating) return;
    createError = createFormError(form);
    if (createError) return;
    creating = true;
    try {
      await api('/api/v1/families', { method: 'POST', body: JSON.stringify(buildCreatePayload(form, allowRoles)) });
      feedback.success('Family created');
      form = { name: '', display_name: '', email: '', password: '', role: 'family_admin' };
      onChanged(false);
      await load();
    } catch (err) {
      createError = conflictMessage(err, 'Could not create the family');
    } finally {
      creating = false;
    }
  }

  void load();
</script>

<section class="grid grid-cols-1 gap-6 border-t pt-6 md:grid-cols-[minmax(0,15rem)_1fr] md:gap-10" style="border-color: var(--border);">
  <div>
    <h2 class="section-heading">Families</h2>
    <p class="mt-1 text-xs leading-relaxed" style="color: var(--ink-muted);">
      Create, rename, suspend or delete the families on this instance. Suspended families cannot sign in or sync.
    </p>
  </div>

  <div class="space-y-6">
    {#if loadError}
      <p role="alert" class="text-xs" style="color: var(--danger);">{loadError}</p>
    {:else if families === null}
      <span class="sr-only" role="status">Loading families…</span>
    {:else if families.length === 0}
      <p class="text-xs" style="color: var(--ink-muted);">No families yet.</p>
    {:else}
      <ul class="divide-y" style="border-color: var(--border);">
        {#each families as family (family.id)}
          {@const busy = pendingId === family.id}
          <li class="space-y-2 py-3" style="border-color: var(--border);">
            <div class="flex flex-wrap items-center gap-x-3 gap-y-2">
              {#if editingId === family.id}
                <label class="sr-only" for={`family-name-${family.id}`}>Family name</label>
                <input
                  id={`family-name-${family.id}`}
                  class="input-field min-w-0 flex-1"
                  bind:value={editName}
                  disabled={busy}
                  onkeydown={(e) => {
                    if (e.isComposing || e.keyCode === 229) return;
                    if (e.key === 'Enter') { e.preventDefault(); void saveRename(family); }
                    else if (e.key === 'Escape') { e.preventDefault(); editingId = ''; setRowError(family.id, ''); }
                  }}
                />
                <button type="button" class="btn-primary" disabled={busy} onclick={() => saveRename(family)}>{busy ? 'Saving…' : 'Save'}</button>
                <button type="button" class="btn-quiet" disabled={busy} onclick={() => { editingId = ''; setRowError(family.id, ''); }}>Cancel</button>
              {:else}
                <span class="min-w-0 flex-1 text-sm font-medium" style="color: var(--ink);">
                  {family.name}{#if family.id === user.family_id}<span class="text-xs font-normal" style="color: var(--ink-muted);"> · your family</span>{/if}
                </span>
                <span class="text-xs" style="color: {family.status === 'active' ? 'var(--pine-ink)' : 'var(--ink-muted)'};">{statusLabel(family)}</span>
                <span class="font-mono-meta text-xs tabular-nums" style="color: var(--ink-muted);">{formatFamilyDate(family.created_at)}</span>
              {/if}
            </div>
            {#if editingId !== family.id}
              <div class="flex flex-wrap gap-2">
                {#if isDeleting(family)}
                  <button type="button" class="btn-destructive" disabled={busy || !!pendingId} onclick={(e) => remove(family, e.currentTarget)}>Retry delete</button>
                {:else}
                  <button type="button" class="btn-secondary" disabled={!!pendingId} onclick={() => { editingId = family.id; editName = family.name; setRowError(family.id, ''); }}>Rename</button>
                  <button type="button" class="btn-secondary" disabled={!!pendingId} onclick={() => toggle(family)}>
                    {busy ? 'Saving…' : family.status === 'suspended' ? 'Reactivate' : 'Suspend'}
                  </button>
                  <button type="button" class="btn-destructive" disabled={!!pendingId} onclick={(e) => remove(family, e.currentTarget)}>Delete</button>
                {/if}
              </div>
            {/if}
            {#if isDeleting(family)}
              <p class="text-xs" style="color: var(--ink-muted);">Cleanup did not finish. The family is offline; retry the delete to finish removing it.</p>
            {/if}
            {#if rowError[family.id]}
              <p role="alert" class="text-xs" style="color: var(--danger);">{rowError[family.id]}</p>
            {/if}
          </li>
        {/each}
      </ul>
    {/if}

    <form class="space-y-3 border-t pt-6" style="border-color: var(--border);" onsubmit={create}>
      <h3 class="text-sm font-medium" style="color: var(--ink);">New family</h3>
      <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
        <div>
          <label for="new-family-name" class="field-label">Family name</label>
          <input id="new-family-name" class="input-field mt-1 w-full" bind:value={form.name} disabled={creating} />
        </div>
        <div>
          <label for="new-family-display" class="field-label">Admin display name</label>
          <input id="new-family-display" class="input-field mt-1 w-full" autocomplete="off" bind:value={form.display_name} disabled={creating} />
        </div>
        <div>
          <label for="new-family-email" class="field-label">Admin email</label>
          <input id="new-family-email" type="email" class="input-field mt-1 w-full" autocomplete="off" bind:value={form.email} disabled={creating} />
        </div>
        <div>
          <label for="new-family-password" class="field-label">Admin password</label>
          <input id="new-family-password" type="password" class="input-field mt-1 w-full" autocomplete="new-password" bind:value={form.password} disabled={creating} />
        </div>
        {#if allowRoles}
          <div>
            <label for="new-family-role" class="field-label">Role</label>
            <select id="new-family-role" class="input-field mt-1 w-full" bind:value={form.role} disabled={creating}>
              {#each FAMILY_ROLES as r}<option value={r.value}>{r.label}</option>{/each}
            </select>
          </div>
        {/if}
      </div>
      {#if createError}
        <p role="alert" class="text-xs" style="color: var(--danger);">{createError}</p>
      {/if}
      <button type="submit" class="btn-primary" disabled={creating}>{creating ? 'Creating…' : 'Create family'}</button>
    </form>
  </div>
</section>
