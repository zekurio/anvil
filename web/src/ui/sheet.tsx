import type { JSX } from "@solidjs/web";
import { Dialog as DialogRoot, DialogBackdrop, DialogClose, DialogContent, DialogTitle } from "@ui-sdk/solid/dialog";
import { Drawer, DrawerBackdrop, DrawerContent, DrawerHandle } from "@ui-sdk/solid/drawer";
import { createSignal, For, Show } from "solid-js";

import { shellQuote } from "../lib/shell";
import { Icon, type IconName } from "./icon";
import { isPhone, openOnceMounted } from "./media";

/* ---------- SheetSection ---------- */

export interface SheetSectionProps {
  title: string;
  collapsible?: boolean;
  /** Whether a collapsible section starts open. Default true. */
  defaultOpen?: boolean;
  children?: JSX.Element;
}

/** One titled block of a SideSheet. Sections are separated by a line. */
export function SheetSection(props: SheetSectionProps) {
  const [open, setOpen] = createSignal(() => props.defaultOpen !== false);
  const isOpen = () => !props.collapsible || open();
  return (
    <section class="av-sec">
      <Show when={props.collapsible} fallback={<h3 class="av-sec-head">{props.title}</h3>}>
        <h3 class="av-sec-heading">
          <button type="button" class="av-sec-head" aria-expanded={isOpen() ? "true" : "false"} onClick={() => setOpen(!open())}>
            {props.title}
            <Icon name={isOpen() ? "chevron-up" : "chevron-down"} size={14} />
          </button>
        </h3>
      </Show>
      <Show when={isOpen()}>
        <div class="av-sec-body">{props.children}</div>
      </Show>
    </section>
  );
}

/* ---------- SideSheet ---------- */

export interface SideSheetProps {
  title: string;
  /** Type and position: "Video · node 4 of 6". */
  subtitle?: string;
  icon?: IconName;
  /** Wider panel for job details and flow maps. */
  size?: "default" | "wide";
  /**
   * Whether the sheet takes the page behind it out of reach. The flow editor
   * passes false: its sheet sits in the stage so the canvas and the palette
   * keep working while a node or a test result is open.
   */
  modal?: boolean;
  onClose?: () => void;
  /** Sheet-level actions: destructive left, a `.av-spacer`, then the rest. */
  footer?: JSX.Element;
  open?: boolean;
  children?: JSX.Element;
}

function SheetHead(props: { title: string; subtitle?: string; icon?: IconName; dialog: boolean; onClose?: () => void }) {
  return (
    <header class="av-sheet-head">
      <Show when={props.icon}>{(name) => <Icon name={name()} size={16} />}</Show>
      <div class="av-sheet-titles">
        <Show when={props.dialog} fallback={<h2 class="av-sheet-title">{props.title}</h2>}>
          <DialogTitle class="av-sheet-title">{props.title}</DialogTitle>
        </Show>
        <Show when={props.subtitle}>
          <div class="av-sheet-sub">{props.subtitle}</div>
        </Show>
      </div>
      <Show
        when={props.dialog}
        fallback={
          <button type="button" class="av-btn av-btn-ghost av-btn-sm av-btn-icon av-sheet-x" aria-label="Close" title="Close" onClick={() => props.onClose?.()}>
            <Icon name="x" size={14} />
          </button>
        }
      >
        <DialogClose class="av-btn av-btn-ghost av-btn-sm av-btn-icon av-sheet-x" aria-label="Close" title="Close">
          <Icon name="x" size={14} />
        </DialogClose>
      </Show>
    </header>
  );
}

/**
 * The one place where details are edited. By default a modal panel the full
 * height of the window, on its right edge, over a scrim: the page behind is
 * inert, Tab stays inside, and Escape, a press on the scrim, or the close
 * button closes it and returns focus to where it came from. On a phone it
 * slides up from the bottom instead, nearly the window's height, and a swipe
 * down closes it too. A non-modal sheet is docked in its stage instead and
 * leaves the rest of the page live; on a phone it rests on the lower half of
 * the window, its grabber pulls it up to nearly the full height, and a swipe
 * down closes it.
 */
/** Where a docked sheet rests on a phone: over the lower half of the window, or pulled up over nearly all of it. */
const DOCKED_SNAPS = [0.5, 0.92];

export function SideSheet(props: SideSheetProps) {
  const open = openOnceMounted(() => props.open !== false);
  return (
    <Show
      when={props.modal !== false}
      fallback={
        <Show
          when={isPhone()}
          fallback={
            <Show when={props.open !== false}>
              <aside class={["av-sheet", "av-sheet-panel", { "av-sheet-wide": props.size === "wide" }]} aria-label={props.title}>
                <SheetHead title={props.title} subtitle={props.subtitle} icon={props.icon} dialog={false} onClose={props.onClose} />
                <div class="av-sheet-body">{props.children}</div>
                <Show when={props.footer}>
                  <footer class="av-sheet-foot">{props.footer}</footer>
                </Show>
              </aside>
            </Show>
          }
        >
          <Drawer
            open={open()}
            modal={false}
            snapPoints={DOCKED_SNAPS}
            onOpenChange={(open) => {
              if (!open) props.onClose?.();
            }}
          >
            <DrawerContent class="av-sheet av-sheet-docked" aria-label={props.title} initialFocus="none">
              <DrawerHandle class="av-sheet-grip" aria-label="Resize" />
              <SheetHead title={props.title} subtitle={props.subtitle} icon={props.icon} dialog={false} onClose={props.onClose} />
              <div class="av-sheet-body">{props.children}</div>
              <Show when={props.footer}>
                <footer class="av-sheet-foot">{props.footer}</footer>
              </Show>
            </DrawerContent>
          </Drawer>
        </Show>
      }
    >
      <DialogRoot
        open={open()}
        presentation={isPhone() ? "sheet" : "dialog"}
        onOpenChange={(open) => {
          if (!open) props.onClose?.();
        }}
      >
        <DialogBackdrop class="av-scrim" />
        <DialogContent class={["av-sheet", { "av-sheet-wide": props.size === "wide" }]} initialFocus="content">
          <SheetHead title={props.title} subtitle={props.subtitle} icon={props.icon} dialog onClose={props.onClose} />
          <div class="av-sheet-body">{props.children}</div>
          <Show when={props.footer}>
            <footer class="av-sheet-foot">{props.footer}</footer>
          </Show>
        </DialogContent>
      </DialogRoot>
    </Show>
  );
}

/* ---------- BottomSheet ---------- */

export interface BottomSheetProps {
  /** Names the sheet for screen readers: "Add node". */
  label: string;
  open: boolean;
  /** Runs for every way of closing: a swipe down, Escape, a press on the scrim. */
  onClose: () => void;
  children?: JSX.Element;
}

/**
 * A panel of the page that slides up from the bottom edge over a scrim, on a
 * phone, where the page has no room for it beside the content: the flow
 * editor's node palette. Modal, like a dialog.
 */
export function BottomSheet(props: BottomSheetProps) {
  const open = openOnceMounted(() => props.open);
  return (
    <Drawer
      open={open()}
      onOpenChange={(open) => {
        if (!open) props.onClose();
      }}
    >
      <DrawerBackdrop class="av-scrim" />
      <DrawerContent class="av-bottomsheet" aria-label={props.label}>
        {props.children}
      </DrawerContent>
    </Drawer>
  );
}

/* ---------- CommandPreview ---------- */

export interface CommandPreviewProps {
  /** argv, e.g. ["-i", "{input}", "-c:v", "libsvtav1"]. */
  args: string[];
  prefix?: string;
  label?: string;
}

/** Read-only block showing the ffmpeg arguments anvil will run, shell-quoted the way "copy" would put them. */
export function CommandPreview(props: CommandPreviewProps) {
  return (
    <pre class="av-code" aria-label={props.label ?? "Command preview"}>
      <Show when={props.prefix}>
        <span class="av-code-dim">{shellQuote(props.prefix ?? "")} </span>
      </Show>
      <For each={props.args} keyed={false}>
        {(arg, index) => (
          <>
            {index > 0 ? " " : ""}
            <span class={{ "av-code-flag": arg().startsWith("-"), "av-code-dim": /^\{.*\}$/.test(arg()) }}>{shellQuote(arg())}</span>
          </>
        )}
      </For>
    </pre>
  );
}
