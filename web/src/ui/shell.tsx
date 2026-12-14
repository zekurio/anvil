import type { JSX } from "@solidjs/web";
import { Drawer, DrawerBackdrop, DrawerContent } from "@ui-sdk/solid/drawer";
import { children, createContext, For, Show, useContext } from "solid-js";

import { Icon, Logo, type IconName } from "./icon";
import { isPhone } from "./media";

/* ---------- Sidebar ---------- */

export type SidebarItem =
  | {
      id: string;
      label: string;
      icon: IconName;
      count?: number | string;
      countLabel?: string;
      /** Makes the item a link. Without it the item is a button that reports `onChange(id)`. */
      href?: string;
    }
  | { section: string };

export interface SidebarProps {
  items: SidebarItem[];
  /** The id of the current item. */
  value?: string;
  onChange?: (id: string) => void;
  /** Version, worker count. Mono. */
  footer?: JSX.Element;
  /** Where the wordmark links to. */
  home?: string;
  /** Small ghost icon buttons in the footer: theme, sign out. */
  actions?: JSX.Element;
}

type NavItem = Extract<SidebarItem, { id: string }>;

const asNav = (item: SidebarItem): NavItem | undefined => ("id" in item ? item : undefined);
const sectionOf = (item: SidebarItem): string => ("section" in item ? item.section : "");

function NavEntry(props: { item: NavItem; current: boolean; onSelect: () => void }) {
  const body = () => (
    <>
      <Icon name={props.item.icon} size={16} />
      <span class="av-nav-label">{props.item.label}</span>
      <Show when={props.item.count != null}>
        <span class="av-nav-count" title={props.item.countLabel}>{props.item.count}<span class="av-sr-only"> {props.item.countLabel}</span></span>
      </Show>
    </>
  );
  return (
    <Show
      when={props.item.href}
      fallback={
        <button type="button" class="av-nav-item" aria-current={props.current ? "page" : undefined} onClick={() => props.onSelect()}>
          {body()}
        </button>
      }
    >
      {(href) => (
        // Always written, "false" included: the router manages aria-current only on links that leave it out,
        // and it marks exact matches alone, which would drop the mark on /libraries/movies/rules.
        <a class="av-nav-item" href={href()} aria-current={props.current ? "page" : "false"} onClick={() => props.onSelect()}>
          {body()}
        </a>
      )}
    </Show>
  );
}

/** App navigation: the wordmark, then sections of items, 220px on `bg`. */
export function Sidebar(props: SidebarProps) {
  return (
    <nav class="av-sidebar" aria-label="Main">
      <div class="av-sidebar-brand">
        <Show when={props.home} fallback={<Logo variant="wordmark" size={32} />}>
          {(home) => (
            <a class="av-sidebar-home" href={home()} aria-label="anvil, home">
              <Logo variant="wordmark" size={32} />
            </a>
          )}
        </Show>
      </div>
      <div class="av-sidebar-nav">
        <For each={props.items} keyed={(item) => ("section" in item ? `section:${item.section}` : item.id)}>
          {(item) => (
            <Show when={asNav(item())} fallback={<div class="av-nav-section">{sectionOf(item())}</div>}>
              {(nav) => <NavEntry item={nav()} current={props.value === nav().id} onSelect={() => props.onChange?.(nav().id)} />}
            </Show>
          )}
        </For>
      </div>
      <Show when={props.footer || props.actions}>
        <div class="av-sidebar-foot">
          <span>{props.footer}</span>
          <Show when={props.actions}>
            <div class="av-sidebar-actions">{props.actions}</div>
          </Show>
        </div>
      </Show>
    </nav>
  );
}

/* ---------- Navigation drawer ---------- */

/**
 * Opens the Sidebar where it is a drawer, on narrow screens. The app frame
 * provides it; a Topbar under it shows the menu button there. A frame without
 * a Sidebar, such as the flow editor's, provides none.
 */
export const NavDrawer = createContext<{ open: () => void } | undefined>(undefined);

/**
 * The Sidebar as a drawer from the left edge, for phones. Modal: the page
 * behind is inert and does not scroll. A swipe back, the scrim and Escape
 * close it, and focus returns to the Topbar's menu button.
 */
export function SidebarDrawer(props: { open: boolean; onClose: () => void; children: JSX.Element }) {
  let content: HTMLElement | undefined;
  // Into the drawer on the current item, so Tab and Enter pick up where the page is.
  const initialFocus = () => content?.querySelector<HTMLElement>(".av-nav-item[aria-current='page']") ?? content?.querySelector<HTMLElement>(".av-nav-item");
  return (
    <Drawer
      side="left"
      open={props.open}
      onOpenChange={(open) => {
        if (!open) props.onClose();
      }}
    >
      <DrawerBackdrop class="av-scrim" />
      {/* Back to the Topbar's menu button, which opened it without being the drawer's own trigger. */}
      <DrawerContent ref={(el) => (content = el)} class="av-drawer" aria-label="Navigation" initialFocus={initialFocus} finalFocus={() => document.querySelector<HTMLElement>(".av-topbar-menu")}>
        {props.children}
      </DrawerContent>
    </Drawer>
  );
}

/* ---------- Topbar ---------- */

export interface TopbarProps {
  title: string;
  /** Path, last scan, draft state. Mono. */
  meta?: JSX.Element;
  /** A link back to the list this view came from. The flow editor uses it in place of the Sidebar. */
  back?: { href: string; label: string };
  /** The view's actions, primary last. */
  children?: JSX.Element;
}

/**
 * The 48px bar at the top of every view: the object's name, one line of
 * metadata, actions on the right. On a phone the bar stays at the top of the
 * window while the page scrolls, and two or more actions take a row of their
 * own under it that scrolls away with the page.
 */
export function Topbar(props: TopbarProps) {
  const drawer = useContext(NavDrawer);
  const actions = children(() => props.children);
  const count = () => actions.toArray().filter(Boolean).length;
  const ownRow = () => isPhone() && count() > 1;
  return (
    <>
      <header class="av-topbar">
        <Show when={drawer}>
          {(nav) => (
            <button type="button" class="av-btn av-btn-ghost av-btn-icon av-topbar-menu" aria-label="Menu" title="Menu" onClick={() => nav().open()}>
              <Icon name="menu" size={18} />
            </button>
          )}
        </Show>
        <Show when={props.back}>
          {(back) => (
            <a class="av-btn av-btn-ghost av-btn-icon av-topbar-back" href={back().href} aria-label={back().label} title={back().label}>
              <Icon name="arrow-left" size={16} />
            </a>
          )}
        </Show>
        <div class="av-topbar-titles">
          <h1 class="av-topbar-title">{props.title}</h1>
          <Show when={props.meta}>
            <span class="av-topbar-meta">{props.meta}</span>
          </Show>
        </div>
        <Show when={count() > 0 && !ownRow()}>
          <div class="av-topbar-actions">{actions()}</div>
        </Show>
      </header>
      <Show when={ownRow()}>
        <div class="av-topbar-actions av-topbar-row">{actions()}</div>
      </Show>
    </>
  );
}
