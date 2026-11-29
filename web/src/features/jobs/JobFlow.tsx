import { createMemo, createSignal, Loading, onSettled, Show } from "solid-js";

import type { JobFlow, NodeType } from "../../api";
import { appHref } from "../../lib/base";
import { Button, FlowCanvas, NODE_HEIGHT, NODE_WIDTH, StatusBadge, type FlowCanvasNode, type NodeKind } from "../../ui";
import { DecisionList, PlanList } from "./FlowPlan";

/** The node types of the daemon by id. */
export type NodeCatalog = Map<string, NodeType>;

const PAD = 20;
// Room under the lowest node for its port labels.
const PORT_LABELS = 24;
const ZOOM_STEPS = [0.5, 0.67, 0.8, 1, 1.25];

/**
 * How the flow resolved for one job: the outcome, each decision on the way,
 * the plan, and a map of the graph with the file's path drawn in the active
 * edge colour.
 */
export function JobFlowSection(props: { flow: JobFlow; catalog: NodeCatalog }) {
  return (
    <>
      <dl class="av-dl av-dl-sheet">
        <dt>Flow</dt>
        <dd>
          <a class="av-link" href={appHref(`/flows/${props.flow.flow_id}`)}>
            {props.flow.flow_name}
          </a>{" "}
          <span class="av-muted">revision {props.flow.revision}</span>
        </dd>
        <dt>Outcome</dt>
        <dd>
          <StatusBadge status={props.flow.outcome === "skip" ? "skipped" : "done"}>{props.flow.outcome === "skip" ? "Skipped" : "Processed"}</StatusBadge>
        </dd>
      </dl>
      <Show when={props.flow.decisions.length > 0}>
        <div class="av-sub">
          <h4 class="av-sub-title">Decisions</h4>
          <DecisionList lines={props.flow.decisions} />
        </div>
      </Show>
      <Show when={props.flow.plan.length > 0}>
        <div class="av-sub">
          <h4 class="av-sub-title">Plan</h4>
          <PlanList lines={props.flow.plan} />
        </div>
      </Show>
      {/* The node catalog names the nodes; the map waits for it without holding the rest of the sheet. */}
      <Loading fallback={<div class="av-flowmap av-flowmap-loading" />}>
        <Show when={props.catalog}>{(catalog) => <FlowMap flow={props.flow} catalog={catalog()} />}</Show>
      </Loading>
    </>
  );
}

/** Resolves the exact "${from}:${port}" edges taken along `flow.path`, using condition decisions to break ties. */
function takenEdges(flow: JobFlow, catalog: NodeCatalog): ReadonlySet<string> {
  const byId = new Map(flow.graph.nodes.map((node) => [node.id, node]));
  const edges = new Set<string>();
  let conditionIndex = 0;
  for (let i = 0; i < flow.path.length - 1; i++) {
    const from = flow.path[i];
    const to = flow.path[i + 1];
    if (!from || !to) continue;
    const node = byId.get(from);
    const isCondition = node ? catalog.get(node.type)?.kind === "condition" : false;
    let preferredPort: number | undefined;
    if (isCondition) {
      const decision = flow.decisions[conditionIndex++];
      if (decision?.includes(" → true (")) preferredPort = 0;
      else if (decision?.includes(" → false (")) preferredPort = 1;
    }
    const edge =
      (preferredPort !== undefined ? flow.graph.edges.find((candidate) => candidate.from === from && candidate.port === preferredPort && candidate.to === to) : undefined) ??
      flow.graph.edges.find((candidate) => candidate.from === from && candidate.to === to);
    if (edge) edges.add(`${edge.from}:${edge.port}`);
  }
  return edges;
}

function FlowMap(props: { flow: JobFlow; catalog: NodeCatalog }) {
  const [width, setWidth] = createSignal(0);
  // null means fit to width (up to 100%); a number pins a manual zoom level.
  const [manualZoom, setManualZoom] = createSignal<number | null>(null);
  let host: HTMLDivElement | undefined;

  onSettled(() => {
    if (!host) return;
    setWidth(host.clientWidth);
    const observer = new ResizeObserver(() => setWidth(host?.clientWidth ?? 0));
    observer.observe(host);
    return () => observer.disconnect();
  });

  const nodes = createMemo((): FlowCanvasNode[] =>
    props.flow.graph.nodes.map((node) => {
      const type = props.catalog.get(node.type);
      // A type the catalog no longer has still draws, as a plain command node under its raw name.
      const kind: NodeKind = type?.kind ?? "command";
      return {
        id: node.id,
        x: node.x,
        y: node.y,
        kind,
        title: node.label || type?.label || node.type,
        summary: props.flow.summaries?.[node.id],
        outputs: type?.outputs,
      };
    }),
  );

  const activeEdges = createMemo(() => takenEdges(props.flow, props.catalog));

  const bounds = createMemo(() => {
    const list = props.flow.graph.nodes;
    if (list.length === 0) return null;
    const left = Math.min(...list.map((node) => node.x));
    const top = Math.min(...list.map((node) => node.y));
    const right = Math.max(...list.map((node) => node.x + NODE_WIDTH));
    const bottom = Math.max(...list.map((node) => node.y + NODE_HEIGHT)) + PORT_LABELS;
    return { left, top, right, bottom, spanX: right - left, spanY: bottom - top };
  });

  const fitZoom = createMemo(() => {
    const box = bounds();
    if (!box || width() === 0) return 1;
    return Math.min(1, (width() - 2 * PAD) / box.spanX);
  });

  const zoom = () => manualZoom() ?? fitZoom();

  const view = createMemo(() => {
    const box = bounds();
    if (!box || width() === 0) return { zoom: 1, offsetX: 0, offsetY: 0, width: 0, height: 0 };
    const k = zoom();
    const contentWidth = Math.ceil(box.spanX * k + 2 * PAD);
    const canvasWidth = Math.max(width(), contentWidth);
    const offsetX = PAD + Math.max(0, (canvasWidth - 2 * PAD - box.spanX * k) / 2) - box.left * k;
    const offsetY = PAD - box.top * k;
    const height = Math.ceil(box.spanY * k + 2 * PAD);
    return { zoom: k, offsetX, offsetY, width: canvasWidth, height };
  });

  const stepZoom = (delta: -1 | 1) => {
    const current = zoom();
    const next =
      delta > 0
        ? ZOOM_STEPS.find((step) => step > current + 0.02)
        : [...ZOOM_STEPS].reverse().find((step) => step < current - 0.02);
    if (next !== undefined) setManualZoom(next);
  };

  const visitedCount = () => new Set(props.flow.path).size;
  const totalCount = () => props.flow.graph.nodes.length;

  return (
    <div class="av-flowmap" role="region" aria-label={`Map of the flow ${props.flow.flow_name} with the path this file took`}>
      <div class="av-flowmap-bar">
        <span class="av-flowmap-meta">
          <span class="av-flowmap-swatch" aria-hidden="true" />
          Path taken
          <Show when={totalCount() > 0}>
            <span class="av-muted">
              {visitedCount()} of {totalCount()} nodes
            </span>
          </Show>
        </span>
        <div class="av-flowmap-tools">
          <Button size="sm" variant="ghost" icon="zoom-out" label="Zoom out" disabled={zoom() <= (ZOOM_STEPS[0] ?? 0.5) + 0.01} onClick={() => stepZoom(-1)} />
          <span class="av-flowmap-zoom">{Math.round(zoom() * 100)}%</span>
          <Button size="sm" variant="ghost" icon="zoom-in" label="Zoom in" disabled={zoom() >= (ZOOM_STEPS[ZOOM_STEPS.length - 1] ?? 1.25) - 0.01} onClick={() => stepZoom(1)} />
          <Show when={manualZoom() !== null}>
            <Button size="sm" variant="ghost" icon="maximize" label="Fit to sheet" onClick={() => setManualZoom(null)} />
          </Show>
        </div>
      </div>
      <div class={["av-flowmap-view", { "av-flowmap-scroll": manualZoom() !== null }]} ref={(el) => (host = el)}>
        <Show when={view().height > 0}>
          <FlowCanvas
            nodes={nodes()}
            edges={props.flow.graph.edges}
            activePath={props.flow.path}
            activeEdges={activeEdges()}
            // The outline marks where the file ended up.
            selectedId={props.flow.path[props.flow.path.length - 1] ?? null}
            interactive={false}
            zoom={view().zoom}
            offsetX={view().offsetX}
            offsetY={view().offsetY}
            width={view().width}
            height={view().height}
            tools={false}
          />
        </Show>
      </div>
    </div>
  );
}
