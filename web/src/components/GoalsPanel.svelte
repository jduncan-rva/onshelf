<script lang="ts">
  import { api } from '../lib/api';
  import { confirmer, feedback } from '../lib/feedback.mjs';
  import { buildGoalPayload, goalProgressRows } from '../lib/goals.mjs';
  import type { StatsResponse } from '../lib/types';

  interface Props {
    stats: StatsResponse;
    year: string;
    onChanged: () => void;
  }
  let { stats, year, onChanged }: Props = $props();

  let editing = $state(false);
  let saving = $state(false);
  let formError = $state('');
  let form = $state({ books: '', pages: '', listening_hours: '' });

  let goal = $derived(stats.goal);
  let rows = $derived(goalProgressRows(stats));

  function startEdit() {
    form = {
      books: goal?.books != null ? String(goal.books) : '',
      pages: goal?.pages != null ? String(goal.pages) : '',
      listening_hours: goal?.listening_hours != null ? String(goal.listening_hours) : ''
    };
    formError = '';
    editing = true;
  }

  function cancel() {
    editing = false;
    formError = '';
  }

  async function save(event: SubmitEvent) {
    event.preventDefault();
    const built = buildGoalPayload(form);
    if ('error' in built) {
      formError = built.error;
      return;
    }
    saving = true;
    formError = '';
    try {
      await api(`/api/v1/goals/${encodeURIComponent(year)}`, {
        method: 'PUT',
        body: JSON.stringify(built.payload)
      });
      editing = false;
      feedback.success(`Saved your ${year} reading goal`);
      onChanged();
    } catch (e) {
      formError = e instanceof Error ? e.message : String(e);
    } finally {
      saving = false;
    }
  }

  function clearGoal() {
    // Capture the year now: the stats year selector may change before confirming.
    const goalYear = year;
    confirmer.ask({
      title: `Clear your ${goalYear} reading goal?`,
      message: `This removes your ${goalYear} targets for books, pages and listening hours. Your reading history is not affected.`,
      confirmLabel: 'Clear goal',
      run: async () => {
        await api(`/api/v1/goals/${encodeURIComponent(goalYear)}`, { method: 'DELETE' });
        editing = false;
        feedback.success(`Cleared your ${goalYear} reading goal`);
        onChanged();
      }
    });
  }
</script>

{#if editing}
  <form
    onsubmit={save}
    class="border-t pt-5" style="border-color: var(--border);"
  >
    <h2 class="font-serif-editorial mb-4 text-lg font-semibold" style="color: var(--ink);">{year} reading goal</h2>
    <div class="grid grid-cols-1 gap-4 sm:grid-cols-3">
      <label class="text-xs font-medium" style="color: var(--ink-muted);">
        Books
        <input type="number" min="1" step="1" bind:value={form.books} class="input-field mt-1.5 block min-h-11 w-full px-3 text-sm" />
      </label>
      <label class="text-xs font-medium" style="color: var(--ink-muted);">
        Pages
        <input type="number" min="1" step="1" bind:value={form.pages} class="input-field mt-1.5 block min-h-11 w-full px-3 text-sm" />
      </label>
      <label class="text-xs font-medium" style="color: var(--ink-muted);">
        Listening hours
        <input type="number" min="1" step="1" bind:value={form.listening_hours} class="input-field mt-1.5 block min-h-11 w-full px-3 text-sm" />
      </label>
    </div>
    {#if formError}
      <p role="alert" class="mt-3 text-xs" style="color: var(--danger);">{formError}</p>
    {/if}
    <div class="mt-4 flex flex-wrap items-center gap-2">
      <button type="submit" disabled={saving} class="btn-primary touch-target min-h-11 rounded-lg px-4 text-sm font-medium">Save</button>
      {#if goal}
        <button type="button" onclick={clearGoal} class="btn-secondary touch-target min-h-11 rounded-lg px-4 text-sm font-medium">Clear goal</button>
      {/if}
      <button type="button" onclick={cancel} class="touch-target min-h-11 px-3 text-sm hover:underline" style="color: var(--ink-muted);">Cancel</button>
    </div>
  </form>
{:else if goal && rows.length > 0}
  <section
    class="border-t pt-5" style="border-color: var(--border);"
  >
    <div class="mb-3 flex items-center justify-between">
      <h2 class="font-serif-editorial text-lg font-semibold" style="color: var(--ink);">Your {year} goals</h2>
      <button type="button" onclick={startEdit} class="touch-target min-h-11 px-3 text-xs hover:underline" style="color: var(--ink-muted);">Edit</button>
    </div>
    <div class="space-y-3">
      {#each rows as row}
        <div>
          <div class="font-mono-meta text-xs" style="color: var(--ink-body);">{row.text}</div>
          <div class="mt-1.5 h-1 w-full overflow-hidden rounded-full" style="background-color: var(--panel);" role="presentation">
            <div class="h-full rounded-full" style="width: {row.pct}%; background-color: var(--ink-muted);"></div>
          </div>
        </div>
      {/each}
    </div>
  </section>
{:else}
  <div>
    <button type="button" onclick={startEdit} class="touch-target min-h-11 px-1 text-xs hover:underline" style="color: var(--ink-muted);">Set a reading goal</button>
  </div>
{/if}
