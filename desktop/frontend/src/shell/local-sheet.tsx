// A sheet whose open state lives in the component that shows it. While it is mounted the
// phone's Back closes it like the sheets that have a signal of their own (phone.tsx).
import { signal } from "@preact/signals";
import type { ComponentProps } from "preact";
import { useLayoutEffect, useRef } from "preact/hooks";
import { Sheet } from "../ui/Sheet";

/** closeLocalSheet closes the open LocalSheet; null when there is none. */
export const closeLocalSheet = signal<(() => void) | null>(null);

export function LocalSheet(props: ComponentProps<typeof Sheet>) {
  const onClose = useRef(props.onClose);
  onClose.current = props.onClose;
  useLayoutEffect(() => {
    const unregister = () => {
      if (closeLocalSheet.peek() === close) {
        closeLocalSheet.value = null;
      }
    };
    const close = () => {
      // At once, not on unmount: Back compares the open screens with the history entry right after this.
      unregister();
      onClose.current();
    };
    closeLocalSheet.value = close;
    return unregister;
  }, []);
  return <Sheet {...props} />;
}
