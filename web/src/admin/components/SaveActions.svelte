<script lang="ts">
  import { Button } from '$lib/components/ui/button/index.js';
  import { Spinner } from '$lib/components/ui/spinner/index.js';
  import { translations } from '../i18n.svelte';
  import { ArrowUndo, Save } from '../icons';

  // 고친 값이 있을 때만 나타나는 되돌리기·저장 버튼. 저장 중에는 버튼을 잠시 막고 진행을 보여 줍니다.
  let { dirty, busy, onRevert, onSave, canSave = true }: { dirty: boolean; busy: boolean; onRevert: () => void; onSave: () => void; canSave?: boolean } = $props();

  const t = translations({ revert: 'Revert', save: 'Save', saving: 'Saving…' }, { revert: '되돌리기', save: '저장', saving: '저장 중…' });
</script>

{#if dirty || busy}
  <Button variant="outline" disabled={busy} onclick={onRevert}><ArrowUndo aria-hidden="true" />{t().revert}</Button>
  <Button disabled={busy || !canSave} onclick={onSave}>{#if busy}<Spinner aria-hidden="true" />{t().saving}{:else}<Save aria-hidden="true" />{t().save}{/if}</Button>
{/if}
