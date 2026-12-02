import { useIsRouting, useLocation } from "@solidjs/router";
import type { JSX } from "@solidjs/web";
import { createEffect, createSignal, Errored, Loading, Show } from "solid-js";

import { unreachable } from "../api";
import { appHref } from "../lib/base";
import { Banner, ErrorState, isPhone, LinkButton, LoadingState, NavDrawer, SidebarDrawer } from "../ui";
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
 * phone the Sidebar is a drawer from the left edge that the Topbar's menu
 * button opens; picking an item, a swipe back, the scrim, Escape and any
 * navigation close it.
 */
export function AppShell(props: { children?: JSX.Element }) {
  // A navigation keeps the old view until the next one is ready; aria-busy draws the accent line that says so.
  const routing = useIsRouting();
  const location = useLocation();
  const [navOpen, setNavOpen] = createSignal(false);

  // A drawer left open on a phone must not open again by itself after a trip through the wide layout.
  createEffect(
    () => [location.pathname, isPhone()],
    () => {
      setNavOpen(false);
    },
  );

  return (
    <NavDrawer value={{ open: () => setNavOpen(true) }}>
      <div class="av-app">
        <Show when={isPhone()} fallback={<AppSidebar />}>
          <SidebarDrawer open={navOpen()} onClose={() => setNavOpen(false)}>
            <AppSidebar onPick={() => setNavOpen(false)} />
          </SidebarDrawer>
        </Show>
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
