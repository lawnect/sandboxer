<script lang="ts">
  import { onMount } from 'svelte';
  import { toast } from 'svelte-sonner';
  import * as Alert from '$lib/components/ui/alert/index.js';
  import { Button } from '$lib/components/ui/button/index.js';
  import * as Dialog from '$lib/components/ui/dialog/index.js';
  import * as Empty from '$lib/components/ui/empty/index.js';
  import * as Field from '$lib/components/ui/field/index.js';
  import * as InputGroup from '$lib/components/ui/input-group/index.js';
  import { Skeleton } from '$lib/components/ui/skeleton/index.js';
  import { Spinner } from '$lib/components/ui/spinner/index.js';
  import * as Table from '$lib/components/ui/table/index.js';
  import { api, isAbortError } from '../api';
  import ConfirmNameDialog from '../components/ConfirmNameDialog.svelte';
  import IconButton from '../components/IconButton.svelte';
  import PageHead from '../components/PageHead.svelte';
  import SsoSettings from '../components/SsoSettings.svelte';
  import StatusBadge from '../components/StatusBadge.svelte';
  import TruncateText from '../components/TruncateText.svelte';
  import { formatAgo, formatDateTime } from '../format';
  import { translations } from '../i18n.svelte';
  import { Delete, Key, LockClosed, People20, Person, PersonAdd, Warning } from '../icons';
  import { explain, fieldOf, type FieldName } from '../messages';
  import { session } from '../session.svelte';
  import type { Admin } from '../types';

  const t = translations({
    title: 'Administrators',
    add: 'Add administrator',
    listLabel: 'Administrators',
    colName: 'Username',
    colCreated: 'Added',
    colLastLogin: 'Last sign-in',
    colActions: 'Actions',
    you: 'You',
    never: 'Never',
    changePassword: (name: string) => `Change password for ${name}`,
    deleteAdmin: (name: string) => `Delete ${name}`,
    addTitle: 'Add administrator',
    addIntro: 'New administrators have full access to all settings in this console.',
    name: 'Username',
    password: 'Password',
    passwordPlaceholder: 'At least 12 characters',
    passwordHint: 'Cannot be recovered if lost.',
    cancel: 'Cancel',
    create: 'Add administrator',
    creating: 'Adding…',
    added: 'Administrator added.',
    passwordTitle: (name: string) => `Change password for ${name}`,
    passwordOwn: 'Enter your current password and a new password. All other sessions will be signed out.',
    passwordOther: 'Set a new password. This administrator will be signed out of all active sessions.',
    currentPassword: 'Current password',
    newPassword: 'New password',
    savePassword: 'Update password',
    saving: 'Updating…',
    passwordChanged: 'Password updated.',
    deleteTitle: 'Delete administrator?',
    deleteWarning: 'This account will be signed out immediately and will no longer have access to the console.',
    deleteSubmit: 'Delete administrator',
    deleted: 'Administrator deleted.',
    loadFailed: 'Failed to load administrators.',
    emptyTitle: 'No administrators found',
  }, {
    title: '관리자',
    add: '관리자 추가',
    listLabel: '관리자 목록',
    colName: '관리자 이름',
    colCreated: '추가일',
    colLastLogin: '마지막 로그인',
    colActions: '작업',
    you: '본인',
    never: '기록 없음',
    changePassword: (name: string) => `${name} 비밀번호 변경`,
    deleteAdmin: (name: string) => `${name} 삭제`,
    addTitle: '관리자 추가',
    addIntro: '새 관리자는 이 콘솔의 모든 설정을 변경할 수 있습니다.',
    name: '관리자 이름',
    password: '비밀번호',
    passwordPlaceholder: '12자 이상',
    passwordHint: '분실 시 복구할 수 없습니다.',
    cancel: '취소',
    create: '관리자 추가',
    creating: '추가 중…',
    added: '관리자가 추가되었습니다.',
    passwordTitle: (name: string) => `${name} 비밀번호 변경`,
    passwordOwn: '현재 비밀번호와 새 비밀번호를 입력하세요. 다른 기기의 세션은 모두 로그아웃됩니다.',
    passwordOther: '새 비밀번호를 설정하세요. 이 관리자의 모든 활성 세션이 로그아웃됩니다.',
    currentPassword: '현재 비밀번호',
    newPassword: '새 비밀번호',
    savePassword: '비밀번호 변경',
    saving: '변경 중…',
    passwordChanged: '비밀번호가 변경되었습니다.',
    deleteTitle: '관리자를 삭제할까요?',
    deleteWarning: '삭제 즉시 로그아웃되며 더 이상 관리 콘솔에 접근할 수 없습니다.',
    deleteSubmit: '관리자 삭제',
    deleted: '관리자가 삭제되었습니다.',
    loadFailed: '관리자 목록을 불러오지 못했습니다.',
    emptyTitle: '등록된 관리자가 없습니다',
  });

  let admins = $state<Admin[] | null>(null);
  let loadError = $state('');

  async function load(signal?: AbortSignal): Promise<void> {
    try {
      admins = (await api<{ admins: Admin[] }>('GET', '/admins', undefined, { signal })).admins;
      loadError = '';
    } catch (cause) {
      if (!isAbortError(cause)) loadError = explain(cause);
    }
  }
  onMount(() => {
    const controller = new AbortController();
    void load(controller.signal);
    return () => controller.abort();
  });

  // 관리자 추가
  let addOpen = $state(false);
  let addName = $state('');
  let addPassword = $state('');
  let addBusy = $state(false);
  let addError = $state('');
  let addFields = $state<Partial<Record<FieldName, string>>>({});

  function openAdd(): void {
    addName = '';
    addPassword = '';
    addError = '';
    addFields = {};
    addOpen = true;
  }

  function closeAdd(): void {
    addOpen = false;
    addName = '';
    addPassword = '';
    addError = '';
    addFields = {};
  }

  async function submitAdd(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    if (addBusy) return;
    addBusy = true;
    addError = '';
    addFields = {};
    try {
      await api('POST', '/admins', { name: addName, password: addPassword });
      closeAdd();
      toast.success(t().added);
      await load();
    } catch (cause) {
      const field = fieldOf(cause);
      if (field) addFields = { [field]: explain(cause) };
      else addError = explain(cause);
    } finally {
      addBusy = false;
    }
  }

  // 비밀번호 변경
  let pwTarget = $state<Admin | null>(null);
  let currentPassword = $state('');
  let newPassword = $state('');
  let pwBusy = $state(false);
  let pwError = $state('');
  let pwFields = $state<Partial<Record<FieldName, string>>>({});
  const pwSelf = $derived(pwTarget !== null && pwTarget.id === session.admin?.id);

  function openPassword(admin: Admin): void {
    pwTarget = admin;
    currentPassword = '';
    newPassword = '';
    pwError = '';
    pwFields = {};
  }

  function closePassword(): void {
    pwTarget = null;
    currentPassword = '';
    newPassword = '';
    pwError = '';
    pwFields = {};
  }

  async function submitPassword(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    if (pwBusy || !pwTarget) return;
    pwBusy = true;
    pwError = '';
    pwFields = {};
    try {
      await api('PUT', `/admins/${encodeURIComponent(pwTarget.id)}/password`, { currentPassword: pwSelf ? currentPassword : '', newPassword });
      closePassword();
      toast.success(t().passwordChanged);
    } catch (cause) {
      const field = fieldOf(cause);
      if (field) pwFields = { [field]: explain(cause) };
      else pwError = explain(cause);
    } finally {
      pwBusy = false;
    }
  }

  // 삭제
  let deleting = $state<Admin | null>(null);
  let deleteBusy = $state(false);
  let deleteError = $state('');

  async function deleteAdmin(): Promise<void> {
    if (!deleting || deleteBusy) return;
    deleteBusy = true;
    deleteError = '';
    try {
      await api('DELETE', `/admins/${encodeURIComponent(deleting.id)}`);
      deleting = null;
      toast.success(t().deleted);
      await load();
    } catch (cause) {
      deleteError = explain(cause);
    } finally {
      deleteBusy = false;
    }
  }
</script>

<PageHead title={t().title}>
  {#snippet action()}<Button onclick={openAdd}><PersonAdd aria-hidden="true" />{t().add}</Button>{/snippet}
</PageHead>

<div class="grid gap-4">
  {#if loadError && !admins}
    <Alert.Root variant="destructive"><Warning aria-hidden="true" /><Alert.Description>{t().loadFailed} {loadError}</Alert.Description></Alert.Root>
  {:else if !admins}
    <Skeleton class="h-48 w-full" />
  {:else if admins.length === 0}
    <Empty.Root class="border border-dashed bg-card">
      <Empty.Header><Empty.Media variant="icon"><People20 class="size-5" aria-hidden="true" /></Empty.Media><Empty.Title>{t().emptyTitle}</Empty.Title></Empty.Header>
    </Empty.Root>
  {:else}
    {#if loadError}<Alert.Root variant="destructive"><Warning aria-hidden="true" /><Alert.Description>{t().loadFailed} {loadError}</Alert.Description></Alert.Root>{/if}
    <div class="overflow-hidden border bg-card">
      <Table.Root aria-label={t().listLabel}>
        <Table.Header class="bg-muted">
          <Table.Row class="hover:bg-transparent">
            <Table.Head class="first:pl-4">{t().colName}</Table.Head>
            <Table.Head class="hidden sm:table-cell">{t().colCreated}</Table.Head>
            <Table.Head class="hidden md:table-cell">{t().colLastLogin}</Table.Head>
            <Table.Head class="w-24 last:pr-4"><span class="sr-only">{t().colActions}</span></Table.Head>
          </Table.Row>
        </Table.Header>
        <Table.Body>
          {#each admins as admin (admin.id)}
            <Table.Row>
              <Table.Cell class="first:pl-4">
                <span class="flex min-w-0 items-center gap-2"><TruncateText text={admin.name} class="max-w-56 font-medium" />{#if admin.id === session.admin?.id}<StatusBadge label={t().you} tone="ok" />{/if}{#if admin.ssoBound}<StatusBadge label="SSO" tone="off" />{/if}</span>
                <span class="mt-1 block text-xs text-muted-foreground md:hidden">{t().colLastLogin}: {admin.lastLoginAt ? formatAgo(admin.lastLoginAt) : t().never}</span>
              </Table.Cell>
              <Table.Cell class="hidden text-muted-foreground sm:table-cell" title={formatDateTime(admin.createdAt)}>{formatAgo(admin.createdAt)}</Table.Cell>
              <Table.Cell class="hidden text-muted-foreground md:table-cell" title={admin.lastLoginAt ? formatDateTime(admin.lastLoginAt) : undefined}>{admin.lastLoginAt ? formatAgo(admin.lastLoginAt) : t().never}</Table.Cell>
              <Table.Cell class="last:pr-4">
                <div class="flex justify-end gap-0.5">
                  {#if !admin.ssoOnly}<IconButton label={t().changePassword(admin.name)} icon={Key} onclick={() => openPassword(admin)} />{/if}
                  {#if admin.id !== session.admin?.id}<IconButton label={t().deleteAdmin(admin.name)} icon={Delete} onclick={() => { deleteError = ''; deleting = admin; }} />{/if}
                </div>
              </Table.Cell>
            </Table.Row>
          {/each}
        </Table.Body>
      </Table.Root>
    </div>
  {/if}

  <SsoSettings />
</div>

<Dialog.Root bind:open={() => addOpen, (next) => { if (!next && !addBusy) closeAdd(); }}>
  <Dialog.Content class="sm:max-w-md" escapeKeydownBehavior={addBusy ? 'ignore' : 'close'} interactOutsideBehavior={addBusy ? 'ignore' : 'close'}>
    <form class="grid gap-4" onsubmit={submitAdd}>
      <Dialog.Header>
        <Dialog.Title>{t().addTitle}</Dialog.Title>
        <Dialog.Description>{t().addIntro}</Dialog.Description>
      </Dialog.Header>
      {#if addError}<Alert.Root variant="destructive" role="alert"><Warning aria-hidden="true" /><Alert.Description>{addError}</Alert.Description></Alert.Root>{/if}
      <Field.Group>
        <Field.Field data-invalid={addFields.name ? true : undefined}>
          <Field.Label for="add-admin-name">{t().name}</Field.Label>
          <InputGroup.Root>
            <InputGroup.Addon><Person aria-hidden="true" /></InputGroup.Addon>
            <InputGroup.Input id="add-admin-name" bind:value={addName} autocomplete="off" spellcheck={false} required aria-invalid={addFields.name ? true : undefined} />
          </InputGroup.Root>
          {#if addFields.name}<Field.Error>{addFields.name}</Field.Error>{/if}
        </Field.Field>
        <Field.Field data-invalid={addFields.password ? true : undefined}>
          <Field.Label for="add-admin-password">{t().password}</Field.Label>
          <InputGroup.Root>
            <InputGroup.Addon><LockClosed aria-hidden="true" /></InputGroup.Addon>
            <InputGroup.Input id="add-admin-password" type="password" bind:value={addPassword} placeholder={t().passwordPlaceholder} autocomplete="new-password" minlength={12} required aria-invalid={addFields.password ? true : undefined} />
          </InputGroup.Root>
          {#if addFields.password}<Field.Error>{addFields.password}</Field.Error>{:else}<Field.Description>{t().passwordHint}</Field.Description>{/if}
        </Field.Field>
      </Field.Group>
      <Dialog.Footer>
        <Button variant="outline" disabled={addBusy} onclick={closeAdd}>{t().cancel}</Button>
        <Button type="submit" disabled={addBusy}>{#if addBusy}<Spinner aria-hidden="true" />{t().creating}{:else}<PersonAdd aria-hidden="true" />{t().create}{/if}</Button>
      </Dialog.Footer>
    </form>
  </Dialog.Content>
</Dialog.Root>

<Dialog.Root bind:open={() => pwTarget !== null, (next) => { if (!next && !pwBusy) closePassword(); }}>
  <Dialog.Content class="sm:max-w-md" escapeKeydownBehavior={pwBusy ? 'ignore' : 'close'} interactOutsideBehavior={pwBusy ? 'ignore' : 'close'}>
    {#if pwTarget}
      <form class="grid gap-4" onsubmit={submitPassword}>
        <Dialog.Header>
          <Dialog.Title>{t().passwordTitle(pwTarget.name)}</Dialog.Title>
          <Dialog.Description>{pwSelf ? t().passwordOwn : t().passwordOther}</Dialog.Description>
        </Dialog.Header>
        {#if pwError}<Alert.Root variant="destructive" role="alert"><Warning aria-hidden="true" /><Alert.Description>{pwError}</Alert.Description></Alert.Root>{/if}
        <Field.Group>
          {#if pwSelf}
            <Field.Field data-invalid={pwFields.currentPassword ? true : undefined}>
              <Field.Label for="current-password">{t().currentPassword}</Field.Label>
              <InputGroup.Root>
                <InputGroup.Addon><LockClosed aria-hidden="true" /></InputGroup.Addon>
                <InputGroup.Input id="current-password" type="password" bind:value={currentPassword} autocomplete="current-password" required aria-invalid={pwFields.currentPassword ? true : undefined} />
              </InputGroup.Root>
              {#if pwFields.currentPassword}<Field.Error>{pwFields.currentPassword}</Field.Error>{/if}
            </Field.Field>
          {/if}
          <Field.Field data-invalid={pwFields.password ? true : undefined}>
            <Field.Label for="new-password">{t().newPassword}</Field.Label>
            <InputGroup.Root>
              <InputGroup.Addon><Key aria-hidden="true" /></InputGroup.Addon>
              <InputGroup.Input id="new-password" type="password" bind:value={newPassword} placeholder={t().passwordPlaceholder} autocomplete="new-password" minlength={12} required aria-invalid={pwFields.password ? true : undefined} />
            </InputGroup.Root>
            {#if pwFields.password}<Field.Error>{pwFields.password}</Field.Error>{:else}<Field.Description>{t().passwordHint}</Field.Description>{/if}
          </Field.Field>
        </Field.Group>
        <Dialog.Footer>
          <Button variant="outline" disabled={pwBusy} onclick={closePassword}>{t().cancel}</Button>
          <Button type="submit" disabled={pwBusy}>{#if pwBusy}<Spinner aria-hidden="true" />{t().saving}{:else}<Key aria-hidden="true" />{t().savePassword}{/if}</Button>
        </Dialog.Footer>
      </form>
    {/if}
  </Dialog.Content>
</Dialog.Root>

<ConfirmNameDialog id="admin-delete" open={deleting !== null} title={t().deleteTitle} warning={t().deleteWarning} targetName={deleting?.name ?? ''} submitLabel={t().deleteSubmit} busy={deleteBusy} error={deleteError} onConfirm={deleteAdmin} onClose={() => { deleting = null; }} />
