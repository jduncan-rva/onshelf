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
    <h2 class="section-heading mb-4">{year} reading goal</h2>
    <div class="grid grid-cols-1 gap-4 sm:grid-cols-3">
      <label class="field-label">
        Books
        <input type="number" min="1" step="1" bind:value={form.books} class="input-field font-mono-meta mt-1.5 block w-full" />
      </label>
      <label class="field-label">
        Pages
        <input type="number" min="1" step="1" bind:value={form.pages} class="input-field font-mono-meta mt-1.5 block w-full" />
      </label>
      <label class="field-label">
        Listening hours
        <input type="number" min="1" step="1" bind:value={form.listening_hours} class="input-field font-mono-meta mt-1.5 block w-full" />
      </label>
    </div>
    {#if formError}
      <p role="alert" class="alert alert-error mt-3 text-xs">{formError}</p>
    {/if}
    <div class="mt-4 flex flex-wrap items-center gap-2">
      <button type="submit" disabled={saving} class="btn-primary">Save</button>
      {#if goal}
        <button type="button" onclick={clearGoal} class="btn-secondary">Clear goal</button>
      {/if}
      <button type="button" onclick={cancel} class="btn-quiet">Cancel</button>
    </div>
  </form>
{:else if goal && rows.length > 0}
  <section
    class="border-t pt-5" style="border-color: var(--border);"
  >
    <div class="mb-3 flex items-center justify-between">
      <h2 class="section-heading">Your {year} goals</h2>
      <button type="button" onclick={startEdit} class="btn-quiet text-xs">Edit</button>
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
    <button type="button" onclick={startEdit} class="btn-quiet text-xs">Set a reading goal</button>
  </div>
{/if}
