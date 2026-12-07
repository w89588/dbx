const connectionNameCollator = new Intl.Collator(undefined, { numeric: true, sensitivity: "base" });

/** Shared name comparator so every display-only surface sorts identically. */
export function compareConnectionListNames(left: string, right: string): number {
  return connectionNameCollator.compare(left, right);
}
