<script lang="ts">
  import { onMount } from 'svelte';
  import { t } from '$lib/i18n';
  import ConfirmDialog from './ConfirmDialog.svelte';
  import { ApiRequestError } from '$lib/api/client';
  import {
    cancelUpgrade, cancelUpgradeInstallation, checkUpgrade, downloadUpgrade, getUpgradeInstallation,
    getUpgradeStatus, installUpgrade, preflightUpgrade, uploadUpgrade,
  } from '$lib/api/upgrade';
  import type {
    UpgradeChannel, UpgradeInstallPreflight, UpgradeInstallTask, UpgradeOffer, UpgradePackageRef, UpgradeStatus,
  } from '$lib/api/upgrade';

  const taskStorageKey = 'nvr-upgrade-install-task';
  const terminalStates = new Set(['succeeded', 'rolled_back', 'failed', 'canceled', 'recovery_required']);

  let status = $state<UpgradeStatus | null>(null);
  let offer = $state<UpgradeOffer | null>(null);
  let channel = $state<UpgradeChannel>('stable');
  let version = $state('');
  let file = $state<File | null>(null);
  let error = $state('');
  let busy = $state(false);
  let checked = $state(false);
  let reconnecting = $state(false);
  let accessError = $state<401 | 403 | null>(null);
  let installation = $state<UpgradeInstallTask | null>(null);
  let preflight = $state<{ ref: UpgradePackageRef; report: UpgradeInstallPreflight } | null>(null);
  let confirming = $state(false);
  let pendingAcceptance = $state<{
    ref: UpgradePackageRef; previousID?: string; message: string; until: number;
  } | null>(null);
  let taskID: string | null = null;
  let refreshNumber = 0;
  let upload: AbortController | undefined;

  let installActive = $derived(
    pendingAcceptance !== null ||
    Boolean(installation && !terminalStates.has(installation.state)) ||
    Boolean(status?.installation && !terminalStates.has(status.installation.state)),
  );
  let active = $derived(installActive || ['downloading', 'uploading', 'committing'].includes(status?.task?.state ?? ''));
  let cancelable = $derived(status?.task?.state === 'downloading' || status?.task?.state === 'uploading');
  let preflightCurrent = $derived(
    preflight && status?.prepared?.tag === preflight.ref.tag && status.prepared.digest === preflight.ref.digest
      ? preflight : null,
  );

  function followTask(task: UpgradeInstallTask | null) {
    installation = task;
    taskID = task?.id ?? null;
    try {
      if (task && !terminalStates.has(task.state)) sessionStorage.setItem(taskStorageKey, task.id);
      else sessionStorage.removeItem(taskStorageKey);
    } catch {
      // Live status still works when browser storage is disabled.
    }
  }

  async function refresh(signal?: AbortSignal) {
    const number = ++refreshNumber;
    try {
      const latest = await getUpgradeStatus(signal);
      if (signal?.aborted || number !== refreshNumber) return;
      status = latest;
      accessError = null;
      if (!latest.installer_ready && (taskID || pendingAcceptance)) {
        reconnecting = installActive || !installation;
        if (pendingAcceptance && Date.now() >= pendingAcceptance.until) {
          error = pendingAcceptance.message;
          pendingAcceptance = null;
        }
        return;
      }

      let task = latest.installation ?? null;
      if (taskID && taskID !== task?.id && (!installation || !terminalStates.has(installation.state))) {
        try {
          task = await getUpgradeInstallation(taskID, signal);
        } catch (e) {
          if (!(e instanceof ApiRequestError && e.code === 'UPGRADE_TASK_NOT_FOUND')) throw e;
        }
        if (signal?.aborted || number !== refreshNumber) return;
      }
      followTask(task);
      if (pendingAcceptance) {
        const { ref, previousID, message, until } = pendingAcceptance;
        if (task?.tag === ref.tag && task.digest === ref.digest && (task.id !== previousID || !terminalStates.has(task.state))) {
          pendingAcceptance = null;
        } else if (Date.now() >= until) {
          error = message;
          pendingAcceptance = null;
        }
      }
      reconnecting = pendingAcceptance !== null;
    } catch (e) {
      if (signal?.aborted || number !== refreshNumber) return;
      if (e instanceof ApiRequestError && (e.status === 401 || e.status === 403)) {
        accessError = e.status;
        reconnecting = false;
        confirming = false;
        return;
      }
      const interrupted = e instanceof TypeError ||
        (e instanceof ApiRequestError && (e.status === 502 || e.status === 503 || e.status === 504));
      if (interrupted || status || taskID || pendingAcceptance) {
        reconnecting = true;
      } else {
        reconnecting = false;
        error = (e as Error).message;
      }
    }
  }

  onMount(() => {
    try {
      taskID = sessionStorage.getItem(taskStorageKey);
    } catch {
      // The updater exposes its latest task without browser storage.
    }
    const controller = new AbortController();
    let polling = false;
    async function poll() {
      if (polling) return;
      polling = true;
      try {
        await refresh(controller.signal);
      } finally {
        polling = false;
      }
    }
    void poll();
    const timer = window.setInterval(() => {
      if (!accessError && (active || busy || reconnecting)) void poll();
    }, 2000);
    return () => {
      window.clearInterval(timer);
      controller.abort();
      upload?.abort();
    };
  });

  async function run(action: () => Promise<void>) {
    error = '';
    busy = true;
    try {
      await action();
    } catch (e) {
      if (!(e instanceof DOMException && e.name === 'AbortError')) error = (e as Error).message;
    } finally {
      busy = false;
    }
  }

  function clearOffer() {
    checked = false;
    offer = null;
  }

  function check() {
    clearOffer();
    void run(async () => {
      offer = await checkUpgrade(channel, version);
      checked = true;
    });
  }

  function download() {
    const selected = offer;
    if (!selected) return;
    void run(async () => {
      const task = await downloadUpgrade(selected.tag, channel);
      if (status) status = { ...status, task };
    });
  }

  function importFile() {
    const selected = file;
    if (!selected) return;
    void run(async () => {
      upload = new AbortController();
      try {
        await uploadUpgrade(selected, upload.signal);
        await refresh();
      } finally {
        upload = undefined;
      }
    });
  }

  async function cancel() {
    if (!status?.task) return;
    if (upload) {
      upload.abort();
      return;
    }
    try {
      await cancelUpgrade(status.task.id);
      await refresh();
    } catch (e) {
      error = (e as Error).message;
    }
  }

  function checkInstallation() {
    const prepared = status?.prepared;
    if (!prepared?.digest) return;
    const ref = { tag: prepared.tag, digest: prepared.digest };
    preflight = null;
    void run(async () => {
      try {
        preflight = { ref, report: await preflightUpgrade(ref) };
      } finally {
        await refresh();
      }
    });
  }

  async function confirmInstall() {
    if (!status?.install_available || !preflightCurrent || busy || installActive) return;
    const ref = preflightCurrent.ref;
    const previousID = installation?.id;
    confirming = false;
    preflight = null;
    await run(async () => {
      try {
        followTask(await installUpgrade(ref));
      } catch (e) {
        if (e instanceof ApiRequestError && e.code !== 'UPDATER_UNAVAILABLE' && e.message !== 'Unknown error') throw e;
        pendingAcceptance = { ref, previousID, message: (e as Error).message, until: Date.now() + 30_000 };
        reconnecting = true;
      } finally {
        await refresh();
      }
    });
  }

  async function cancelInstallation() {
    const task = installation;
    if (!task?.cancelable) return;
    await run(async () => {
      followTask(await cancelUpgradeInstallation(task.id));
      await refresh();
    });
  }

  function formatDisk(bytes: number) {
    return bytes >= 2 ** 30 ? `${(bytes / 2 ** 30).toFixed(2)} GiB` : `${(bytes / 2 ** 20).toFixed(1)} MiB`;
  }
</script>

<section class="card border th-border p-5 sm:p-8 space-y-5" aria-labelledby="upgrade-title">
  <h3 id="upgrade-title" class="text-lg font-semibold th-text-primary">{t('upgrade.title')}</h3>

  {#if accessError}
    <p role="alert" class="text-sm text-red-600">
      {t(accessError === 401 ? 'errors.AUTH_REQUIRED' : 'upgrade.permissionRequired')}
    </p>
  {:else if status}
    <dl class="grid gap-3 text-sm sm:grid-cols-2">
      <div>
        <dt class="th-text-secondary">{t('upgrade.running')}</dt>
        <dd class="th-text-primary break-all">{status.version}{status.commit ? ` · ${status.commit.slice(0, 12)}` : ''}</dd>
      </div>
      <div>
        <dt class="th-text-secondary">{t('upgrade.platform')}</dt>
        <dd class="th-text-primary">{status.os}/{status.arch} · {status.deployment} · {status.database} · {status.media}</dd>
      </div>
    </dl>
    {#if !status.install_available && !installActive}
      <p class="text-sm th-text-secondary">{t('upgrade.preparationOnly')}</p>
    {/if}

    {#if status.check_available}
      <form class="grid items-end gap-3 sm:grid-cols-[1fr_1fr_auto]" onsubmit={(event) => { event.preventDefault(); check(); }}>
        <label>
          <span class="input-label">{t('upgrade.channel')}</span>
          <select class="input" bind:value={channel} onchange={clearOffer} disabled={busy || active}>
            <option value="stable">{t('upgrade.stable')}</option>
            <option value="prerelease">{t('upgrade.prereleaseOption')}</option>
          </select>
        </label>
        <label>
          <span class="input-label">{t('upgrade.version')}</span>
          <input class="input" bind:value={version} oninput={clearOffer} maxlength="80" placeholder="v1.2.3" disabled={busy || active} />
        </label>
        <button class="btn btn-primary" type="submit" disabled={busy || active}>{t('upgrade.check')}</button>
      </form>
    {/if}

    {#if offer}
      <div class="rounded-lg border th-border p-4 space-y-2">
        <h4 class="font-semibold th-text-primary">{offer.tag} · {t(`upgrade.${offer.channel}`)}</h4>
        <p class="text-sm th-text-secondary">
          {t('upgrade.minimumSource')} {offer.minimum_source} · {offer.bundle_size ? `${(offer.bundle_size / 1048576).toFixed(1)} MiB` : '—'}
        </p>
        {#if offer.notes}
          <p class="max-h-52 overflow-auto whitespace-pre-wrap break-words text-sm th-text-primary">{offer.notes}</p>
        {/if}
        {#if offer.compatible && status.prepare_available}
          <button class="btn btn-primary" type="button" disabled={busy || active} onclick={download}>{t('upgrade.download')}</button>
        {:else if offer.incompatibility}
          <p class="text-sm th-text-secondary">{offer.incompatibility}</p>
        {/if}
      </div>
    {:else if checked}
      <p class="text-sm th-text-secondary" role="status">{t('upgrade.noRelease')}</p>
    {/if}

    {#if status.prepare_available}
      <form class="flex flex-wrap items-end gap-3 border-t th-border pt-4" onsubmit={(event) => { event.preventDefault(); importFile(); }}>
        <label>
          <span class="input-label">{t('upgrade.offlinePackage')}</span>
          <input class="input max-w-full" type="file" accept=".nvr-update" disabled={busy || active}
            onchange={(event) => file = event.currentTarget.files?.[0] ?? null} />
        </label>
        <button class="btn btn-secondary" type="submit" disabled={!file || busy || active}>{t('upgrade.import')}</button>
      </form>
    {:else if status.prepare_reason}
      <p class="text-sm th-text-secondary">{status.prepare_reason}</p>
    {/if}

    {#if status.prepared}
      <div class="rounded-lg border th-border p-4 space-y-3">
        <h4 class="text-sm font-semibold th-text-primary">{t('upgrade.preparedPackage')} {status.prepared.tag}</h4>
        {#if status.prepared.notes && status.prepared.tag !== offer?.tag}
          <details class="text-sm th-text-secondary">
            <summary class="cursor-pointer">{t('upgrade.releaseNotes')}</summary>
            <p class="max-h-52 overflow-auto whitespace-pre-wrap break-words mt-2">{status.prepared.notes}</p>
          </details>
        {/if}
        {#if !status.prepared.compatible && status.prepared.incompatibility}
          <p class="text-sm th-text-secondary">{status.prepared.incompatibility}</p>
        {/if}
        {#if status.install_available && status.prepared.compatible && status.prepared.digest}
          {#if preflightCurrent}
            {@const report = preflightCurrent.report}
            <p class="text-sm th-text-primary">{report.source.version} → {report.target.version}</p>
            <dl class="text-sm grid gap-2 sm:grid-cols-2">
              <div><dt class="th-text-secondary">{t('upgrade.requiredDisk')}</dt><dd>{formatDisk(report.required_bytes)}</dd></div>
              <div><dt class="th-text-secondary">{t('upgrade.freeBackupDisk')}</dt><dd>{formatDisk(report.state_free_bytes)}</dd></div>
              <div><dt class="th-text-secondary">{t('upgrade.freeBinaryDisk')}</dt><dd>{formatDisk(report.binary_free_bytes)}</dd></div>
              <div><dt class="th-text-secondary">{t('upgrade.freeDataDisk')}</dt><dd>{formatDisk(report.data_free_bytes)}</dd></div>
            </dl>
            <p class="text-sm th-text-secondary">{t('upgrade.recordingGap')}</p>
            <button class="btn btn-primary" type="button" disabled={busy || active} onclick={() => confirming = true}>{t('upgrade.install')}</button>
          {:else}
            <button class="btn btn-secondary" type="button" disabled={busy || active} onclick={checkInstallation}>{t('upgrade.preflight')}</button>
          {/if}
        {/if}
      </div>
    {/if}
    {#if status.task}
      <div class="flex flex-wrap items-center gap-3">
        <p class="text-sm th-text-primary" role="status">
          {t(`upgrade.task.${status.task.state}`)} {status.task.tag ?? ''}
        </p>
        {#if cancelable}
          <button class="btn btn-secondary" type="button" onclick={cancel}>{t('upgrade.cancel')}</button>
        {/if}
      </div>
      {#if status.task.error}
        <p role="alert" class="text-sm text-red-600">{status.task.error}</p>
      {/if}
    {/if}
    {#if installation}
      <div class="rounded-lg border th-border p-4 space-y-2">
        <p class="text-sm font-semibold th-text-primary" role="status">
          {t(`upgrade.installState.${installation.state}`)} · {installation.tag}
        </p>
        <p class="text-sm th-text-secondary break-all">{t('upgrade.taskID')} {installation.id}</p>
        {#if installation.elapsed_ms}
          <p class="text-sm th-text-secondary">{t('upgrade.elapsed', { seconds: (installation.elapsed_ms / 1000).toFixed(1) })}</p>
        {/if}
        {#if installation.error}
          <p role="alert" class="text-sm text-red-600">{installation.error}</p>
        {/if}
        {#if installation.warning}
          <p role="alert" class="text-sm th-text-secondary">{installation.warning}</p>
        {/if}
        {#if installation.recovered_recordings}
          <p class="text-sm th-text-secondary">{t('upgrade.recoveredRecordings', { count: installation.recovered_recordings })}</p>
        {/if}
        {#if installation.state === 'recovery_required'}
          <p class="text-sm th-text-secondary">{t('upgrade.recoveryHelp')}</p>
        {/if}
        {#if installation.cancelable && !reconnecting}
          <button class="btn btn-secondary" type="button" disabled={busy} onclick={cancelInstallation}>{t('upgrade.cancelInstallation')}</button>
        {/if}
      </div>
    {/if}
  {:else if !error && !reconnecting}
    <p role="status" class="text-sm th-text-secondary">{t('upgrade.loading')}</p>
  {/if}
  {#if reconnecting}
    <p role="status" class="text-sm th-text-secondary">{t('upgrade.reconnecting')}</p>
  {/if}
  {#if !accessError && error && error !== status?.task?.error}
    <p role="alert" class="text-sm text-red-600">{error}</p>
  {/if}
</section>

{#if confirming && status?.install_available && preflightCurrent && !installActive}
  <ConfirmDialog
    title={t('upgrade.install')}
    message={t('upgrade.confirmInstallation', { version: preflightCurrent.ref.tag })}
    confirmText={t('upgrade.confirmButton')}
    onconfirm={confirmInstall}
    oncancel={() => confirming = false}
  />
{/if}
