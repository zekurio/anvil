import { createSignal, onSettled } from "solid-js";

/**
 * The phone layout: the width at which the Sidebar becomes a drawer, tables
 * become cards and overlays become sheets. Every `max-width: 760px` rule in
 * the styles is this query.
 */
const query = typeof matchMedia === "function" ? matchMedia("(max-width: 760px)") : undefined;
const [phone, setPhone] = createSignal(query?.matches ?? false);
query?.addEventListener("change", (event) => setPhone(event.matches));

/** Whether the window is at phone width now. Overlays read it as they open. */
export const isPhone = phone;

/**
 * `open`, held back until the overlay has mounted. A dialog the SDK creates
 * already open never shows when it presents as a sheet: its content stays
 * hidden. Opening it right after mount takes the same path as any later open.
 */
export function openOnceMounted(open: () => boolean): () => boolean {
  const [mounted, setMounted] = createSignal(false);
  onSettled(() => {
    setMounted(true);
  });
  return () => mounted() && open();
}
