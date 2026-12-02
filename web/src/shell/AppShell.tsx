import { useIsRouting, useLocation } from "@solidjs/router";
import type { JSX } from "@solidjs/web";
import { createEffect, createSignal, Errored, Loading, Show } from "solid-js";

import { unreachable } from "../api";
import { appHref } from "../lib/base";
import { Banner, ErrorState, LinkButton, LoadingState, NavDrawer } from "../ui";
import { AddLibraryDialog } from "./AddLibraryDialog";
import { AppSidebar } from "./AppSidebar";

/** One line above every view while the daemon does not answer. Data on screen is the last known. */
export function ConnectionBanner() {
  return (
    <Show when={unreachable()}>
      <Banner tone="warning">The daemon is not answering. Showing the last known state.</Banner>
    </Show>
  );
}

/**
 * A page region with its own boundaries: a slow or failing page never takes
 * the navigation down with it. `escape` is a way out for a frame that has no
 * navigation of its own.
 */
export function PageBoundary(props: { children: JSX.Element; escape?: JSX.Element }) {
  return (
    <Errored
      fallback={(error, reset) => (
        <ErrorState title="This page could not be loaded" error={error()} onRetry={reset}>
          {props.escape}
        </ErrorState>
      )}
    >
      <Loading fallback={<LoadingState />}>{props.children}</Loading>
    </Errored>
  );
}

/**
 * The app frame: Sidebar on the left, the routed view on the right. On a
 * narrow screen the Sidebar is a drawer that the Topbar's menu button opens;
 * picking an item, the scrim, Escape and any navigation close it.
 */
export function AppShell(props: { children?: JSX.Element }) {
  // A navigation keeps the old view until the next one is ready; aria-busy draws the accent line that says so.
  const routing = useIsRouting();
  const location = useLocation();
  const [navOpen, setNavOpen] = createSignal(false);
  let frame: HTMLDivElement | undefined;

  createEffect(
    () => location.pathname,
    () => {
      setNavOpen(false);
    },
  );

  const open = () => {
    setNavOpen(true);
    // Into the drawer, on the current item when there is one, once it is visible.
    requestAnimationFrame(() => frame?.querySelector<HTMLElement>(".av-sidebar [aria-current='page'], .av-sidebar .av-nav-item")?.focus());
  };
  const close = () => {
    if (!navOpen()) return;
    setNavOpen(false);
    frame?.querySelector<HTMLElement>(".av-topbar-menu")?.focus();
  };

  return (
    <NavDrawer value={{ open }}>
      <div
        ref={frame}
        class="av-app"
        data-nav={navOpen() ? "open" : undefined}
        onKeyDown={(event) => {
          if (event.key === "Escape" && navOpen()) close();
        }}
      >
        <AppSidebar onPick={() => setNavOpen(false)} />
        <button type="button" class="av-nav-scrim" tabindex={-1} aria-hidden="true" onClick={close} />
        <div class="av-main" aria-busy={routing() ? "true" : undefined}>
          <ConnectionBanner />
          <PageBoundary>{props.children}</PageBoundary>
        </div>
        <AddLibraryDialog />
      </div>
    </NavDrawer>
  );
}

/** The frame of a full-bleed view such as the flow editor: no Sidebar, the Topbar carries a back link. */
export function BareShell(props: { children?: JSX.Element }) {
  const routing = useIsRouting();
  return (
    <div class="av-main av-main-full" aria-busy={routing() ? "true" : undefined}>
      <ConnectionBanner />
      {/* A view that failed to load has no Topbar, so the way back is offered here. */}
      <PageBoundary escape={<LinkButton href={appHref("/flows")}>Back to flows</LinkButton>}>{props.children}</PageBoundary>
    </div>
  );
}
