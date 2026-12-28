<script lang="ts">
  import Skeleton from './Skeleton.svelte';
  import { api } from '../lib/api';
  import { confirmer, feedback } from '../lib/feedback.mjs';
  import {
    applyInstanceAdminChange,
    canListOwnFamilyMembers,
    canManageInstanceAdmins,
    createRevokeGrantSpec,
    grantAccountLabel,
    grantKey,
    hasRoutedEmail,
    isSelfGrant,
    loadInstanceAdminGrants,
    loadOwnFamilyMembers,
    matchOwnFamilyMembers
  } from '../lib/instanceAdmins.mjs';
  import type { User } from '../lib/types';

  interface InstanceAdminGrant {
    family_id: string;
    family_name: string;
    user_id: string;
    email: string | null;
  }

  interface OwnFamilyMember extends User {
    hasGrant: boolean;
  }

  interface Props {
    user: User;
    revision: number;
    onSelfRevoke: () => void;
  }

  let { user, revision, onSelfRevoke }: Props = $props();

  const allowed = $derived(canManageInstanceAdmins(user));
  const canListMembers = $derived(canListOwnFamilyMembers(user));

  let grants = $state<InstanceAdminGrant[] | null>(null);
  let grantsLoading = $state(false);
  let grantsError = $state('');
  let members = $state<User[] | null>(null);
  let membersLoading = $state(false);
  let membersError = $state('');
  let actionError = $state('');
  let pendingKey = $state('');

  let grantsSeq = 0;
  let membersSeq = 0;

  const ownFamilyMembers = $derived<OwnFamilyMember[] | null>(
    members !== null && grants !== null
      ? matchOwnFamilyMembers(members, grants, user.family_id)
      : null
  );

  async function refreshGrants() {
    const seq = ++grantsSeq;
    if (!allowed) return;
    grantsLoading = true;
    grantsError = '';
    const result = await loadInstanceAdminGrants({ user, request: api });
    if (seq !== grantsSeq || !allowed) return;
    grantsLoading = false;
    if (result.skipped) return;
    if (result.ok) {
      grants = result.grants;
    } else {
      grants = null;
      grantsError = result.error?.message ?? 'Could not load instance admin grants.';
    }
  }

  async function refreshMembers(targetFamilyId: string) {
    const seq = ++membersSeq;
    if (!canListMembers) return;
    membersLoading = true;
    membersError = '';
    const result = await loadOwnFamilyMembers({
      user: { ...user, family_id: targetFamilyId },
      request: api
    });
    if (seq !== membersSeq || !canListMembers) return;
    membersLoading = false;
    if (result.skipped) return;
    if (result.ok) {
      members = result.members;
    } else {
      members = null;
      membersError = result.error?.message ?? 'Could not load household members.';
    }
  }

  $effect(() => {
    if (!allowed) {
      grantsSeq++;
      grants = null;
      grantsLoading = false;
      grantsError = '';
      actionError = '';
      pendingKey = '';
      return;
    }
    const _rev = revision;
    void _rev;
    void refreshGrants();
  });

  $effect(() => {
    if (!canListMembers) {
      membersSeq++;
      members = null;
      membersLoading = false;
      membersError = '';
      return;
    }
    const familyId = user.family_id;
    void refreshMembers(familyId);
  });

  async function grantMember(member: User) {
    if (!canListMembers || pendingKey) return;
    const key = grantKey(user.family_id, member.id);
    pendingKey = key;
    actionError = '';
    try {
      const result = await applyInstanceAdminChange({
        user,
        request: api,
        familyId: user.family_id,
        userId: member.id,
        action: 'grant'
      });
      if (!result.ok) {
        actionError = result.error?.message ?? 'Could not grant instance admin access.';
        return;
      }
      feedback.success(`Granted instance admin access to ${member.display_name}`);
      await refreshGrants();
    } finally {
      pendingKey = '';
    }
  }

  function revokeGrant(target: {
    family_id: string;
    family_name: string;
    user_id: string;
    accountLabel: string;
  }) {
    if (!allowed || pendingKey) return;
    actionError = '';
    const key = grantKey(target.family_id, target.user_id);
    confirmer.ask(
      createRevokeGrantSpec({
        user,
        request: api,
        familyId: target.family_id,
        familyName: target.family_name,
        userId: target.user_id,
        accountLabel: target.accountLabel,
        onSelfRevoke: () => {
          grants = (grants ?? []).filter((g) => grantKey(g.family_id, g.user_id) !== key);
          onSelfRevoke();
        },
        onRefreshError: () => {
          grants = null;
          grantsError = 'Access was revoked, but current grants could not be refreshed.';
        },
        onSuccess: async (result) => {
          if (result.selfRevoked) return;
          feedback.success(`Revoked instance admin access for ${target.accountLabel}`);
          await refreshGrants();
        }
      })
    );
  }
</script>

{#if allowed}
  <section
    class="grid grid-cols-1 gap-6 border-t pt-6 md:grid-cols-[minmax(0,15rem)_1fr] md:gap-10"
    style="border-color: var(--border);"
  >
    <div>
      <h2 class="section-heading">Instance admins</h2>
      <p class="mt-1 text-xs leading-relaxed" style="color: var(--ink-muted);">
        Control-plane grants that can manage families and instance-wide settings. At least one active family must keep an instance admin.
      </p>
    </div>

    <div class="space-y-6">
      {#if actionError}
        <div role="alert" class="alert alert-error">{actionError}</div>
      {/if}

      <div class="space-y-3">
        <h3 class="subsection-heading">Current grants</h3>

        {#if grantsError}
          <div class="space-y-2">
            <div role="alert" class="alert alert-error">{grantsError}</div>
            <button type="button" onclick={refreshGrants} disabled={grantsLoading} class="btn-secondary">
              {grantsLoading ? 'Loading…' : 'Retry'}
            </button>
          </div>
        {:else if grants === null}
          <div class="space-y-2.5" aria-busy="true">
            <span class="sr-only" role="status">Loading instance admin grants…</span>
            <Skeleton class="h-5 w-2/3" />
            <Skeleton class="h-5 w-1/2" />
          </div>
        {:else if grants.length === 0}
          <p class="text-sm" style="color: var(--ink-muted);">No instance admin grants recorded.</p>
        {:else}
          <ul class="divide-y text-sm" style="border-color: var(--border);">
            {#each grants as g (grantKey(g.family_id, g.user_id))}
              {@const account = grantAccountLabel(g)}
              {@const self = isSelfGrant(user, g.family_id, g.user_id)}
              <li class="flex flex-wrap items-center justify-between gap-2 py-2.5">
                <div class="min-w-0">
                  <div class="break-all" style="color: var(--ink);">
                    <span class={hasRoutedEmail(g) ? '' : 'font-mono-meta text-xs'}>{account}</span>
                    {#if self}
                      <span class="ml-1 text-xs font-medium" style="color: var(--pine-ink);">(you)</span>
                    {/if}
                  </div>
                  <p class="mt-0.5 text-xs" style="color: var(--ink-muted);">
                    {g.family_name}{#if !hasRoutedEmail(g)} · unrouted account{/if}
                  </p>
                </div>
                <button
                  type="button"
                  disabled={pendingKey !== ''}
                  onclick={() =>
                    revokeGrant({
                      family_id: g.family_id,
                      family_name: g.family_name,
                      user_id: g.user_id,
                      accountLabel: account
                    })}
                  class="btn-destructive shrink-0"
                  aria-label="Revoke instance admin access for {account} in {g.family_name}"
                >
                  Revoke
                </button>
              </li>
            {/each}
          </ul>
        {/if}
      </div>

      <div class="space-y-3 border-t pt-5" style="border-color: var(--border);">
        <h3 class="subsection-heading">Your family members</h3>

        {#if !canListMembers}
          <p class="text-xs leading-relaxed" style="color: var(--ink-muted);">
            Member selection is unavailable without household admin access in your family. Existing grants can still be revoked above.
          </p>
        {:else if membersError}
          <div class="space-y-2">
            <div role="alert" class="alert alert-error">{membersError}</div>
            <button
              type="button"
              onclick={() => refreshMembers(user.family_id)}
              disabled={membersLoading}
              class="btn-secondary"
            >
              {membersLoading ? 'Loading…' : 'Retry'}
            </button>
          </div>
        {:else if members === null}
          <div class="space-y-2.5" aria-busy="true">
            <span class="sr-only" role="status">Loading household members…</span>
            <Skeleton class="h-5 w-2/3" />
            <Skeleton class="h-5 w-1/2" />
          </div>
        {:else if grants === null}
          <p class="text-xs" style="color: var(--ink-muted);">
            {#if grantsError}
              Grant actions are unavailable until current grants load.
            {:else}
              Waiting for current grants before showing member actions…
            {/if}
          </p>
        {:else if ownFamilyMembers && ownFamilyMembers.length === 0}
          <p class="text-sm" style="color: var(--ink-muted);">No members found in your family.</p>
        {:else if ownFamilyMembers}
          <ul class="divide-y text-sm" style="border-color: var(--border);">
            {#each ownFamilyMembers as member (member.id)}
              {@const key = grantKey(user.family_id, member.id)}
              <li class="flex flex-wrap items-center justify-between gap-2 py-2.5">
                <div class="min-w-0">
                  <div class="break-words" style="color: var(--ink);">
                    {member.display_name}
                    <span class="text-xs" style="color: var(--ink-muted);">({member.email})</span>
                    {#if member.id === user.id}
                      <span class="ml-1 text-xs font-medium" style="color: var(--pine-ink);">(you)</span>
                    {/if}
                  </div>
                  <p class="mt-0.5 flex flex-wrap items-center gap-2 text-xs" style="color: var(--ink-muted);">
                    <span class="font-mono-meta uppercase" style="color: var(--ink-faint);">{member.role}</span>
                    {#if member.hasGrant}
                      <span style="color: var(--pine-ink);">Instance admin</span>
                    {/if}
                  </p>
                </div>
                {#if member.hasGrant}
                  <button
                    type="button"
                    disabled={pendingKey !== ''}
                    onclick={() =>
                      revokeGrant({
                        family_id: user.family_id,
                        family_name: user.family_name || 'your family',
                        user_id: member.id,
                        accountLabel: member.email || member.display_name
                      })}
                    class="btn-destructive shrink-0"
                    aria-label="Revoke instance admin access for {member.display_name}"
                  >
                    Revoke
                  </button>
                {:else}
                  <button
                    type="button"
                    disabled={pendingKey !== ''}
                    onclick={() => grantMember(member)}
                    class="btn-secondary shrink-0"
                    aria-label="Grant instance admin access to {member.display_name}"
                  >
                    {pendingKey === key ? 'Granting…' : 'Grant'}
                  </button>
                {/if}
              </li>
            {/each}
          </ul>
        {/if}
      </div>
    </div>
  </section>
{/if}
