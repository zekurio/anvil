import { createMemo, createSignal, Errored, isPending, Loading, Match, Show, Switch } from "solid-js";

import { api, createQuery, keys, POLL_LIST, type FileQuery, type FileSort, type FileStatus, type Library, type LibraryFile } from "../../../api";
import { requeueFiles } from "../../../features/jobs/actions";
import { SizeCell, sizeDelta, TimeCell } from "../../../features/jobs/cells";
import { JobBulkBar } from "../../../features/jobs/JobBulkBar";
import { JobSheet } from "../../../features/jobs/JobSheet";
import { cancelable } from "../../../features/jobs/labels";
import { JobBadge } from "../../../features/jobs/parts";
import { Pager, PageSync } from "../../../features/layout/Pager";
import { loadPage } from "../../../features/layout/paging";
import { createSelection } from "../../../features/layout/selection";
import { appHref } from "../../../lib/base";
import { createDebounced } from "../../../lib/debounce";
import { formatBytes, formatCount, joinDot } from "../../../lib/format";
import { useAppData } from "../../../shell/data";
import { Button, DataTable, EmptyState, ErrorState, Input, LinkButton, LoadingRows, Segmented, SideSheet, type DataTableColumn } from "../../../ui";

// One page of rows is in the DOM at a time, so a library of 50,000 files costs the same as one of 100.
const PAGE_SIZE = 100;

type Filter = "all" | "queued" | "running" | "failed" | "done" | "skipped";

const FILTERS: { value: Filter; label: string }[] = [
  { value: "all", label: "All" },
  { value: "queued", label: "Queued" },
  { value: "running", label: "Running" },
  { value: "failed", label: "Failed" },
  { value: "done", label: "Done" },
  { value: "skipped", label: "Skipped" },
];

const STATUS_OF_FILTER: Record<Exclude<Filter, "all">, FileStatus> = { queued: "queued", running: "running", failed: "failed", done: "done", skipped: "skipped" };

const EMPTY: Record<Exclude<Filter, "all">, string> = {
  queued: "Nothing queued",
  running: "Nothing running",
  failed: "No failed files",
  done: "No finished files",
  skipped: "No skipped files",
};

const fileName = (path: string) => path.slice(path.lastIndexOf("/") + 1);

/** One row per package asset: a source can hold several files, each with its own job. */
const fileKey = (file: LibraryFile) => `${file.source_id}:${file.asset_id}`;

/**
 * The Files tab: every file of the library with the state of its job, paged,
 * sorted and filtered by the daemon. The list needs only the library's name;
 * `library` is undefined until the list of libraries has answered.
 */
export function FilesTab(props: { id: number; library: Library | undefined }) {
  const { status } = useAppData();
  const [filter, setFilter] = createSignal<Filter>("all");
  const [sort, setSort] = createSignal<{ key: FileSort; dir: "asc" | "desc" }>({ key: "path", dir: "asc" });
  const [page, setPage] = createSignal(0);
  const [opened, setOpened] = createSignal<LibraryFile | null>(null);
  const search = createDebounced();
  // Constant for this component: the page is keyed by library id.
  const id = () => props.id;
  const name = () => props.library?.name ?? "";
  const disabled = () => props.library?.disabled ?? false;

  const query = createMemo(
    (): FileQuery => ({
      status: filter() === "all" ? undefined : STATUS_OF_FILTER[filter() as Exclude<Filter, "all">],
      q: search.settled() || undefined,
      sort: sort().key,
      dir: sort().dir,
      limit: PAGE_SIZE,
    }),
  );
  const list = createQuery(
    () => keys.libraryFiles(id(), { ...query(), offset: page() * PAGE_SIZE }),
    () => loadPage(page(), PAGE_SIZE, (offset) => api.libraries.files(id(), { ...query(), offset })),
    { deferred: true, poll: POLL_LIST },
  );
  const selection = createSelection(() => list().files, fileKey);
  const now = () => Date.parse(status().server_time);
  // The status poll (2 s) is fresher than the file list (5 s).
  const progressOf = (file: LibraryFile) => status().running.find((live) => live.job_id === file.job_id) ?? file.progress;
  // The open file as the current page has it; its snapshot once it has left the page.
  const openFile = () => {
    const snapshot = opened();
    return snapshot ? (list().files.find((file) => file.path === snapshot.path) ?? snapshot) : undefined;
  };
  const activeKey = () => {
    const file = opened();
    return file ? fileKey(file) : undefined;
  };

  // A changed filter or order starts at the first page.
  const refine = (change: () => void) => {
    change();
    setPage(0);
  };
  // Column keys of the sortable columns are the daemon's sort keys (FileSort).
  const onSort = (key: string) => refine(() => setSort((current) => ({ key: key as FileSort, dir: current.key === key && current.dir === "asc" ? "desc" : "asc" })));

  const selected = () => selection.rows();
  const bulkJobs = () => selected().flatMap((file) => (file.job_id !== undefined ? [{ id: file.job_id, status: file.status, state: file.job_state, last_error: file.last_error }] : []));
  // Queueing again applies to everything that has no job in flight.
  const requeueable = () => selected().filter((file) => !cancelable(file.status));

  const columns: DataTableColumn<LibraryFile>[] = [
    { key: "path", label: "File", path: true, phone: "title" },
    { key: "container", label: "Container", mono: true, width: 84, sortable: false },
    { key: "video_codec", label: "Video", mono: true, width: 136, sortable: false, render: (file) => joinDot(file.video_codec, file.resolution) },
    { key: "audio", label: "Audio", mono: true, width: 96, sortable: false },
    { key: "size", label: "Size", mono: true, width: 216, phone: "meta", render: (file) => <SizeCell input={file.input_size_bytes || file.size_bytes} output={file.output_size_bytes} /> },
    { key: "status", label: "Status", width: 148, phone: "aside", render: (file) => <JobBadge status={file.status} state={file.job_state} progress={progressOf(file)} message={file.last_error} videoResult={file.video_result} /> },
    { key: "updated_at", label: "Updated", width: 108, phone: "meta", render: (file) => <TimeCell iso={file.updated_at} now={now()} /> },
  ];

  return (
    <div class="av-workspace">
      <div class="av-tablearea av-table-wide">
        <Errored fallback={(error, reset) => <ErrorState title="The files could not be loaded" error={error()} onRetry={reset} />}>
          <Loading fallback={<LoadingRows label="Loading files" />}>
            <PageSync requested={list().requested} page={list().page} onPage={setPage} />
            <Show
              when={list().total > 0 || selection.count() > 0 || search.text() || search.settled() || filter() !== "all"}
              fallback={<EmptyLibrary library={props.library} />}
            >
              <Show
                when={selection.count() > 0}
                fallback={
                  <div class="av-toolbar">
                    <div class="av-toolbar-search">
                      <Input size="sm" icon="search" placeholder="Filter by name or path" aria-label="Filter files by name or path" value={search.text()} onInput={(event) => refine(() => search.set(event.currentTarget.value))} />
                    </div>
                    <Segmented size="sm" label="Status" value={filter()} options={FILTERS} onChange={(value) => refine(() => setFilter(value as Filter))} />
                  </div>
                }
              >
                <JobBulkBar
                  count={selection.count()}
                  noun="file"
                  jobs={bulkJobs()}
                  requeue={disabled() ? undefined : { libraryId: id(), paths: requeueable().map((file) => file.path), done: requeueable().filter((file) => file.status === "done").length }}
                  onClear={selection.clear}
                />
              </Show>
              <div class="av-tablearea" aria-busy={isPending(() => list()) ? "true" : undefined}>
                <DataTable
                  label={`Files of ${name()}`}
                  columns={columns}
                  rows={list().files}
                  rowId={fileKey}
                  selected={selection.pageIds()}
                  onSelect={selection.select}
                  sortKey={sort().key}
                  sortDir={sort().dir}
                  onSort={onSort}
                  onRowClick={setOpened}
                  activeId={activeKey()}
                  empty={
                    <Switch fallback={<EmptyState icon="file-video" title="No media files found" />}>
                      <Match when={search.settled() !== ""}>
                        <EmptyState icon="search" title={`No file matches "${search.settled()}"`}>
                          <Button onClick={() => refine(() => search.set(""))}>Clear filter</Button>
                        </EmptyState>
                      </Match>
                      <Match when={filter() !== "all" ? EMPTY[filter() as Exclude<Filter, "all">] : undefined}>{(empty) => <EmptyState icon="file-video" title={empty()} />}</Match>
                    </Switch>
                  }
                />
                <Pager page={list().page} pageSize={PAGE_SIZE} total={list().total} noun="file" pending={isPending(() => list())} onPage={setPage} />
              </div>
            </Show>
          </Loading>
        </Errored>
      </div>
      <Loading>
        <Show when={openFile()}>{(file) => <FileSheet libraryId={id()} disabled={disabled()} file={file()} onClose={() => setOpened(null)} />}</Show>
      </Loading>
    </div>
  );
}

/** Completed jobs include copies, so the change describes output bytes, not free disk space. */
export function OutputChange(props: { library: Library }) {
  const stats = () => props.library.stats;
  const saved = () => stats().saved_bytes;
  return (
    <Show when={stats().measured_input_bytes > 0}>
      <div class="av-output-change">
        <span>{saved() < 0 ? "Output growth" : "Output reduction"}</span>
        <strong>{formatBytes(Math.abs(saved()))}</strong>
        <span class={saved() < 0 ? "av-note-warn" : "av-output-percent"}>{sizeDelta(100 * saved() / stats().measured_input_bytes)}</span>
      </div>
    </Show>
  );
}

function EmptyLibrary(props: { library?: Library }) {
  return (
    <Show when={props.library}>
      {(library) => (
        <div class="av-library-empty">
          <h2>{library().last_scan_at ? "No media files found" : "No files scanned yet"}</h2>
          <p>
            {library().disabled
              ? "Enable this library to scan for files."
              : library().last_scan_at
                ? "Files that match your library rules will appear here."
                : "Scan this folder to find media files."}
          </p>
          <OutputChange library={library()} />
          <Show when={library().stats.done || library().stats.failed || library().stats.skipped || library().stats.pending}>
            <p>
              {joinDot(
                library().stats.done > 0 && `${formatCount(library().stats.done)} done`,
                library().stats.skipped > 0 && `${formatCount(library().stats.skipped)} skipped`,
                library().stats.pending > 0 && `${formatCount(library().stats.pending)} queued`,
                `${formatCount(library().stats.failed)} failed`,
              )}
            </p>
            <LinkButton variant="ghost" href={appHref(`/libraries/${library().id}/history`)}>View history</LinkButton>
          </Show>
        </div>
      )}
    </Show>
  );
}

/** The side sheet of one file: its job when it has one, otherwise what is known without one. */
function FileSheet(props: { libraryId: number; disabled: boolean; file: LibraryFile; onClose: () => void }) {
  const [queueing, setQueueing] = createSignal(false);
  const queue = async () => {
    setQueueing(true);
    await requeueFiles(props.libraryId, [props.file.path]);
    setQueueing(false);
  };
  return (
    <Show
      when={props.file.job_id}
      fallback={
        <SideSheet
          title={fileName(props.file.path)}
          subtitle="No job"
          icon="file-video"
          size="wide"
          onClose={props.onClose}
          footer={
            props.disabled ? undefined : (
              <>
                <span class="av-spacer" />
                <Button size="sm" icon="play" busy={queueing()} onClick={queue}>
                  Queue file
                </Button>
              </>
            )
          }
        >
          <div class="av-jobhead">
            <JobBadge status={props.file.status} />
          </div>
          <div class="av-pad av-stack">
            <dl class="av-dl av-dl-sheet">
              <dt>Path</dt>
              <dd class="av-mono">{props.file.absolute_path}</dd>
              <dt>Size</dt>
              <dd class="av-mono">{formatBytes(props.file.size_bytes)}</dd>
            </dl>
          </div>
        </SideSheet>
      }
    >
      {(jobId) => <JobSheet jobId={jobId()} title={fileName(props.file.path)} onClose={props.onClose} />}
    </Show>
  );
}
