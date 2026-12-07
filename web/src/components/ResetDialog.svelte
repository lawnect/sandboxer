<script lang="ts">
  import * as Alert from '$lib/components/ui/alert/index.js';
  import * as AlertDialog from '$lib/components/ui/alert-dialog/index.js';
  import { Button } from '$lib/components/ui/button/index.js';
  import * as Field from '$lib/components/ui/field/index.js';
  import { Input } from '$lib/components/ui/input/index.js';
  import { Spinner } from '$lib/components/ui/spinner/index.js';
  import { Warning } from '../icons';
  import { storageText } from '../storage/text';

  // 샌드박스 초기화는 되돌릴 수 없어 이름을 입력해야 단추가 켜진다. 이름은 호스트가 알려 준 표시 이름이다.
  let { open = $bindable(false), name, busy, failed, onConfirm }: {
    open: boolean;
    name: string;
    busy: boolean;
    failed: boolean;
    onConfirm: () => void | Promise<void>;
  } = $props();

  let entered = $state('');
  $effect(() => { if (!open) entered = ''; });
  const matches = $derived(name !== '' && entered === name);

  function submit(event: SubmitEvent) {
    event.preventDefault();
    if (!busy && matches) void onConfirm();
  }
</script>

<AlertDialog.Root bind:open onOpenChange={(next) => { if (!next && busy) open = true; }}>
  <AlertDialog.Content class="sm:max-w-md" data-dialog="reset" escapeKeydownBehavior={busy ? 'ignore' : 'close'} interactOutsideBehavior={busy ? 'ignore' : 'close'}>
    <form class="grid gap-4" onsubmit={submit}>
      <AlertDialog.Header>
        <AlertDialog.Title>{storageText().resetTitle}</AlertDialog.Title>
        <AlertDialog.Description class="sr-only">{storageText().resetWarning}</AlertDialog.Description>
      </AlertDialog.Header>
      <Alert.Root variant="destructive"><Warning aria-hidden="true" /><Alert.Description>{storageText().resetWarning}</Alert.Description></Alert.Root>
      <Field.Group>
        <Field.Field>
          <Field.Label for="reset-name" class="flex-wrap gap-x-2">{storageText().resetType}: <strong class="font-semibold">{name}</strong></Field.Label>
          <Input id="reset-name" bind:value={entered} autocomplete="off" spellcheck={false} required />
        </Field.Field>
      </Field.Group>
      {#if failed}<Alert.Root variant="destructive" data-state="failed"><Warning aria-hidden="true" /><Alert.Description>{storageText().resetFailed}</Alert.Description></Alert.Root>{/if}
      <AlertDialog.Footer>
        <Button variant="outline" disabled={busy} onclick={() => { open = false; }}>{storageText().cancel}</Button>
        <Button type="submit" variant="destructive" disabled={busy || !matches}>{#if busy}<Spinner aria-hidden="true" />{storageText().resetting}{:else}{storageText().reset}{/if}</Button>
      </AlertDialog.Footer>
    </form>
  </AlertDialog.Content>
</AlertDialog.Root>
