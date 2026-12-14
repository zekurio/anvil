import { useParams } from "@solidjs/router";
import type { JSX } from "@solidjs/web";
import { createMemo, createSignal, Match, Show, Switch } from "solid-js";

import { api, keys, type Library, type LibraryWrite } from "../../api";
import { flowReplacesInPlace, isScanning, resumeConsequence, scanLibrary, toWrite } from "../../features/libraries/library";
import { appHref } from "../../lib/base";
import { formatBytes, formatCount, formatDateTime, formatRelative, joinDot, plural } from "../../lib/format";
import { run } from "../../lib/mutate";
import { useTitle } from "../../lib/title";
import type { LibraryTab } from "../../routes";
import { useAppData } from "../../shell/data";
import { Banner, Button, confirm, ErrorState, LinkButton, Select, StatBar, Tabs, Topbar, type StatItem } from "../../ui";
import { FilesTab, OutputChange } from "./tabs/Files";
import { HistoryTab } from "./tabs/History";
import { RulesTab } from "./tabs/Rules";
import { SettingsTab } from "./tabs/Settings";

import "./library.css";

/**
 * One library: Topbar and the Files / Rules / History / Settings
 * tabs. The tab is part of the URL (/libraries/:id/:tab?), so reloads and
 * links land on it. Each tab's body lives in ./tabs.
 */
export default function LibraryPage() {
  const params = useParams();
  const id = () => Number(params.id);
  return (
    // Keyed by id: another library is another view, with its own filters,
    // selection and drafts, while renaming keeps the same view alive.
    <Show when={id()} keyed>
      {(libraryId) => <LibraryLoader id={libraryId} tab={(params.tab as LibraryTab | undefined) ?? "files"} />}
    </Show>
  );
}

function LibraryLoader(props: { id: number; tab: LibraryTab }) {
  const { libraries } = useAppData();
  // Once the list no longer has the library, it is gone: a page left on a deleted library says so.
  const library = createMemo<Library | undefined>(() => libraries().find((candidate) => candidate.id === props.id));
  useTitle(() => library()?.name ?? "Library");

  // Built here, not inside the <Show> below: the Files tab asks the daemon by
  // the library's id, which the address already gives, so its request starts
  // with the page rather than after the list of libraries has answered. The
  // tabs are only put on screen once the library is known to exist.
  const tabs = (
    <Switch>
      <Match when={props.tab === "files"}>
        <FilesTab id={props.id} library={library()} />
      </Match>
      <Match when={props.tab === "rules"}>
        <Show when={library()}>{(known) => <RulesTab library={known()} />}</Show>
      </Match>
      <Match when={props.tab === "history"}>
        <Show when={library()}>{(known) => <HistoryTab name={known().name} />}</Show>
      </Match>
      <Match when={props.tab === "settings"}>
        <SettingsTab library={library()} />
      </Match>
    </Switch>
  );

  return (
    <Show
      when={library()}
      fallback={
        <>
          <Topbar title="Library" />
          <ErrorState title="This library does not exist" error={new Error(`No library with ID ${props.id} exists. It may have been deleted.`)}>
            <LinkButton href={appHref("/")}>Open the first library</LinkButton>
          </ErrorState>
        </>
      }
    >
      {(known) => (
        <LibraryView library={known()} tab={props.tab}>
          {tabs}
        </LibraryView>
      )}
    </Show>
  );
}

function LibraryView(props: { library: Library; tab: LibraryTab; children: JSX.Element }) {
  const { status, flows } = useAppData();
  const [busy, setBusy] = createSignal<"flow" | "state" | null>(null);
  const library = () => props.library;
  const id = () => props.library.id;
  const name = () => props.library.name;
  const base = () => appHref(`/libraries/${id()}`);
  const stats = () => library().stats;
  const summary = createMemo(() => {
    const { files, total_bytes, pending, failed } = stats();
    const items: StatItem[] = [
      { label: "Files", value: formatCount(files) },
      { label: "Total size", value: formatBytes(total_bytes) },
      { label: "Queued", value: formatCount(pending), tone: pending ? "running" : undefined },
      { label: "Failed", value: formatCount(failed), tone: failed ? "danger" : undefined },
    ];
    return items;
  });

  // The status poll carries the server's clock, so "4 min ago" keeps counting without a timer.
  const scanned = () => (library().last_scan_at ? `scanned ${formatRelative(library().last_scan_at ?? "", Date.parse(status().server_time))}` : "never scanned");
  const runningNote = () => (stats().running > 0 ? ` ${plural(stats().running, "running job")} ${stats().running === 1 ? "finishes" : "finish"} first.` : "");

  const update = async (kind: "flow" | "state", change: Partial<LibraryWrite>, success: string, failure: string) => {
    setBusy(kind);
    await run(() => api.libraries.update(id(), { ...toWrite(library()), ...change }), { invalidate: [keys.libraries, keys.flows, keys.status], success, failure });
    setBusy(null);
  };

  const assignFlow = async (select: HTMLSelectElement) => {
    const flow = flows().find((candidate) => String(candidate.id) === select.value);
    if (!flow || flow.id === library().flow_id) return;
    if (stats().pending > 0) {
      const agreed = await confirm({
        title: `Use "${flow.name}" for ${name()}?`,
        description: `${plural(stats().pending, "queued file")} ${stats().pending === 1 ? "uses" : "use"} it from the next attempt. Finished files are not processed again.`,
        confirmLabel: "Change flow",
      });
      if (!agreed) {
        // The native select already shows the new choice; put the saved one back.
        select.value = String(library().flow_id);
        return;
      }
    }
    await update("flow", { flow_id: flow.id }, `${name()} now uses ${flow.name}.`, "The flow could not be changed.");
    select.value = String(library().flow_id);
  };

  const pause = () => update("state", { paused: true }, `Paused ${name()}. Running jobs finish.`, "The library could not be paused.");

  const activate = async (wasDisabled: boolean) => {
    setBusy("state");
    const replaces = await flowReplacesInPlace(library().flow_id);
    setBusy(null);
    if (replaces) {
      const agreed = await confirm({
        title: `${wasDisabled ? "Enable" : "Resume"} ${name()}?`,
        description: resumeConsequence(stats().pending),
        confirmLabel: wasDisabled ? "Enable library" : "Resume library",
        cancelLabel: wasDisabled ? "Keep it disabled" : "Keep it paused",
      });
      if (!agreed) return;
    }
    await update(
      "state",
      { disabled: false, paused: false },
      wasDisabled ? `Enabled ${name()}.` : `Resumed ${name()}.`,
      wasDisabled ? "The library could not be enabled." : "The library could not be resumed.",
    );
  };

  return (
    <>
      <Topbar title={name()} meta={<span title={joinDot(library().path, formatDateTime(library().last_scan_at ?? ""))}>{joinDot(library().path, scanned())}</span>}>
        <div class="av-topbar-select">
          <Select
            aria-label="Flow of this library"
            value={String(library().flow_id)}
            disabled={busy() !== null}
            options={flows().map((flow) => ({ value: String(flow.id), label: `Flow: ${flow.name}` }))}
            onChange={(event) => void assignFlow(event.currentTarget)}
          />
        </div>
        <Button icon="refresh-cw" busy={isScanning(id())} disabled={library().disabled} title={library().disabled ? "Enable the library to scan it" : undefined} onClick={() => void scanLibrary(id(), name())}>
          Scan
        </Button>
        <Switch
          fallback={
            <Button icon="pause" busy={busy() === "state"} disabled={busy() !== null} onClick={pause}>
              Pause
            </Button>
          }
        >
          <Match when={library().disabled}>
            <Button icon="play" busy={busy() === "state"} disabled={busy() !== null} onClick={() => void activate(true)}>
              Enable
            </Button>
          </Match>
          <Match when={library().paused}>
            <Button icon="play" busy={busy() === "state"} disabled={busy() !== null} onClick={() => void activate(false)}>
              Resume
            </Button>
          </Match>
        </Switch>
      </Topbar>
      <Show when={library().disabled}>
        <Banner tone="warning">
          Disabled. Watching, scanning and processing are off.{runningNote()}
        </Banner>
      </Show>
      <Show when={!library().disabled && library().paused}>
        <Banner tone="warning">
          Paused. Scans still queue files, but no new job starts.{runningNote()}
        </Banner>
      </Show>
      <div class="av-page-tabs">
        <Tabs
          label={`Views of ${name()}`}
          value={props.tab}
          tabs={[
            { id: "files", label: "Files", href: base() },
            { id: "rules", label: "Rules", count: library().rules.length || undefined, href: `${base()}/rules` },
            { id: "history", label: "History", href: `${base()}/history` },
            { id: "settings", label: "Settings", href: `${base()}/settings` },
          ]}
        />
      </div>
      <Show when={props.tab === "files" && stats().files > 0}>
        <div class="av-page-stats av-library-summary">
          <OutputChange library={library()} />
          <StatBar items={summary()} />
        </div>
      </Show>
      {props.children}
    </>
  );
}
