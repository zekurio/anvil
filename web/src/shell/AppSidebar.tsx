import { useLocation } from "@solidjs/router";
import { Show } from "solid-js";

import { appHref, appPath } from "../lib/base";
import { formatCount, joinDot, plural } from "../lib/format";
import { setTheme, theme } from "../lib/theme";
import { Button, Sidebar, type SidebarItem } from "../ui";
import { openAddLibrary } from "./AddLibraryDialog";
import { useAppData } from "./data";
import { signOut } from "./session";

const ADD_LIBRARY = "add-library";

/** The id of the nav item a pathname belongs to. */
function currentItem(pathname: string): string | undefined {
  let parts: string[];
  try {
    parts = pathname.split("/").filter(Boolean).map(decodeURIComponent);
  } catch {
    // A malformed escape is not a path of this app; the router shows its not-found page.
    return undefined;
  }
  const [first, second] = parts;
  switch (first) {
    case "libraries":
      return second ? `library:${second}` : undefined;
    case "flows":
    case "queue":
    case "settings":
      return first;
    default:
      return undefined;
  }
}

/**
 * The app navigation, filled from the API: libraries with their pending
 * counts, the queue with its size. `onPick` hears every item chosen, so the
 * drawer of a narrow screen can close.
 */
export function AppSidebar(props: { onPick?: () => void }) {
  const { session, status, libraries } = useAppData();
  const location = useLocation();

  const queued = () => {
    const queue = status().queue;
    return (queue.pending ?? 0) + (queue.leased ?? 0) + (queue.retrying ?? 0) + (queue.running ?? 0) + (queue.validating ?? 0) + (queue.replacing ?? 0);
  };

  const items = (): SidebarItem[] => [
    { section: "Libraries" },
    ...libraries().map((library): SidebarItem => ({
      id: `library:${library.id}`,
      label: library.name,
      icon: "library-big",
      count: library.disabled ? "off" : library.stats.pending ? formatCount(library.stats.pending) : undefined,
      countLabel: library.disabled ? "Disabled" : "Queued",
      href: appHref(`/libraries/${library.id}`),
    })),
    { id: ADD_LIBRARY, label: "Add library", icon: "plus" },
    { id: "flows", label: "Flows", icon: "workflow", href: appHref("/flows") },
    { id: "queue", label: "Queue", icon: "list-video", count: queued() ? formatCount(queued()) : undefined, countLabel: "Queued or running", href: appHref("/queue") },
    { id: "settings", label: "Settings", icon: "settings", href: appHref("/settings") },
  ];

  const version = () => (/^\d/.test(status().version) ? `v${status().version}` : status().version);

  return (
    <Sidebar
      home={appHref("/")}
      items={items()}
      value={currentItem(appPath(location.pathname))}
      onChange={(id) => {
        props.onPick?.();
        if (id === ADD_LIBRARY) openAddLibrary();
      }}
      footer={joinDot(version(), plural(status().workers.configured, "worker"))}
      actions={
        <>
          <Button size="sm" variant="ghost" icon={theme() === "dark" ? "sun" : "moon"} label={theme() === "dark" ? "Switch to the light theme" : "Switch to the dark theme"} onClick={() => setTheme(theme() === "dark" ? "light" : "dark")} />
          <Show when={session().auth_required}>
            <Button size="sm" variant="ghost" icon="log-out" label="Sign out" onClick={() => void signOut()} />
          </Show>
        </>
      }
    />
  );
}
