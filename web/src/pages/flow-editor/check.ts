// The live check: after every change the draft graph goes to POST
// /flows/check, debounced, and the answer supplies each node's summary,
// which nodes are invalid, and the issues list. The daemon validates; the
// editor shows.

import { createEffect, createMemo, createSignal, onSettled } from "solid-js";

import { api, type FlowCheck, type Issue, type NodeType } from "../../api";
import type { FlowDraft } from "./draft";
import { sameGraph, type Doc } from "./graph";

const DEBOUNCE_MS = 250;
/** How long a failed check waits before it asks again. */
const RETRY_MS = 3_000;

export type LiveCheck = ReturnType<typeof createLiveCheck>;

export interface LiveCheckSeed {
  /** The check of the graph the draft starts from. */
  check: FlowCheck;
  /** The graph that check describes. A handoff may start from a newer draft than the one that was saved and checked. */
  checked: Doc;
  /** What a node of each type says with every option at its default, for nodes added before the next answer. */
  defaults: Map<string, string>;
}

const sameIssue = (a: Issue, b: Issue) =>
  a.severity === b.severity && a.node_id === b.node_id && a.field === b.field && a.message === b.message;

export function createLiveCheck(draft: FlowDraft, seed: LiveCheckSeed) {
  const [check, setCheck] = createSignal(seed.check);
  /**
   * Issues the daemon reported another way than the check, such as a refused
   * save. They stay on screen until the graph changes or the save is retried:
   * they name problems POST /flows/check cannot see.
   */
  const [reported, setReported] = createSignal<Issue[]>([]);
  /** Summaries to show for nodes the last answer does not know yet, e.g. a duplicate before it is checked. */
  const hints = new Map<string, string>();
  /** The graph the answer on screen describes. */
  let checked: Doc = seed.checked;
  let pending: { doc: Doc; controller: AbortController } | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let disposed = false;

  const send = (doc: Doc) => {
    const controller = new AbortController();
    pending = { doc, controller };
    api.flows.check({ nodes: [...doc.nodes], edges: [...doc.edges] }, controller.signal).then(
      (result) => {
        // An answer to a graph that has changed since is dropped; its successor is already scheduled.
        if (pending?.controller !== controller) return;
        pending = undefined;
        checked = doc;
        // The check is current again: a server-only issue from an older save is stale.
        setReported([]);
        setCheck(() => result);
      },
      () => {
        // A failed check keeps the last answer. The shell reports an unreachable daemon.
        // An aborted one was replaced or disposed of, and is not pending any more.
        if (pending?.controller !== controller) return;
        pending = undefined;
        // The answer on screen describes an older graph, and its errors may block Save and Test
        // although the draft has fixed them. Ask again until the daemon answers; an edit
        // meanwhile clears this timer and schedules its own check.
        if (disposed) return;
        clearTimeout(timer);
        timer = setTimeout(() => {
          const current = draft.current();
          if (!pending && !sameGraph(current, checked)) send(current);
        }, RETRY_MS);
      },
    );
  };

  createEffect(
    () => draft.doc(),
    (doc) => {
      clearTimeout(timer);
      const changed = !sameGraph(doc, checked);
      // A reported issue describes a graph that is being edited away.
      if (changed && reported().length > 0) setReported([]);
      if (pending && !sameGraph(doc, pending.doc)) {
        pending.controller.abort();
        pending = undefined;
      }
      // Moving a node, or renaming the flow, changes nothing the daemon checks.
      if (pending || !changed) return;
      timer = setTimeout(() => send(doc), DEBOUNCE_MS);
    },
  );
  onSettled(() => () => {
    disposed = true;
    clearTimeout(timer);
    pending?.controller.abort();
  });

  const issues = createMemo(() => {
    const live = check().issues;
    const extra = reported();
    if (extra.length === 0) return live;
    return [...live, ...extra.filter((issue) => !live.some((known) => sameIssue(known, issue)))];
  });
  const byNode = createMemo(() => {
    const map = new Map<string, Issue[]>();
    for (const issue of issues()) {
      if (!issue.node_id) continue;
      const list = map.get(issue.node_id);
      if (list) list.push(issue);
      else map.set(issue.node_id, [issue]);
    }
    return map;
  });
  const errors = createMemo(() => issues().filter((issue) => issue.severity === "error"));
  /**
   * The errors that say the graph itself is wrong. A reported issue may name
   * what only a save checks, so Save must stay possible to ask again after it
   * was fixed elsewhere.
   */
  const blockingErrors = createMemo(() => check().issues.filter((issue) => issue.severity === "error"));

  return {
    issues: () => issues(),
    errors,
    blockingErrors,
    warnings: createMemo(() => issues().filter((issue) => issue.severity === "warning")),
    /** Nodes with at least one error. */
    invalidNodes: createMemo(() => new Set(errors().flatMap((issue) => (issue.node_id ? [issue.node_id] : [])))),
    issuesOf: (id: string): Issue[] => byNode().get(id) ?? [],
    invalid: (id: string): boolean => !!check().nodes[id]?.invalid || !!byNode().get(id)?.some((issue) => issue.severity === "error"),
    /** The line under a node's title: its last known summary, never blank while an answer is on the way. */
    summary: (id: string, type: NodeType | undefined): string => check().nodes[id]?.summary ?? hints.get(id) ?? (type ? (seed.defaults.get(type.id) ?? "") : ""),
    /** Lends a new node the summary of the node it was copied from. */
    hint(id: string, summary: string): void {
      hints.set(id, summary);
    },
    /**
     * Shows issues the daemon reported another way, next to those of the last
     * check. A refused save may name problems the check cannot see, such as a
     * move destination that overlaps a library folder; a graph edit or the
     * next check replaces them.
     */
    report(next: Issue[]): void {
      const live = check().issues;
      setReported(() => next.filter((issue) => !live.some((known) => sameIssue(known, issue))));
    },
    /** Drops reported issues before another save, which asks the daemon again. */
    clearReported(): void {
      setReported([]);
    },
  };
}
