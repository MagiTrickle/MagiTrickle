import { tick } from "svelte";

export const tooltip = $state({
  visible: false,
  text: "",
  x: 0,
  y: 0,
  opacity: 0,
});

let describedTarget: HTMLElement | null = null;
let activeAnchor: HTMLElement | null = null;
let showSeq = 0;

function clearDescribedBy() {
  if (describedTarget?.getAttribute("aria-describedby") === "global-tooltip") {
    describedTarget.removeAttribute("aria-describedby");
  }
  describedTarget = null;
}

export async function show(anchor: HTMLElement, text: string) {
  const seq = ++showSeq;
  activeAnchor = anchor;
  clearDescribedBy();
  tooltip.text = text;
  tooltip.visible = true;
  tooltip.opacity = 0;

  const target =
    anchor.querySelector<HTMLElement>("button, a, input, select, textarea, [tabindex]") ?? anchor;
  if (
    !target.hasAttribute("aria-describedby") &&
    target.getAttribute("aria-label")?.trim() !== text.trim()
  ) {
    target.setAttribute("aria-describedby", "global-tooltip");
    describedTarget = target;
  }

  await tick();

  if (seq !== showSeq || !tooltip.visible || !anchor.isConnected) return;

  const tRect = anchor.getBoundingClientRect();
  const tooltipEl = document.getElementById("global-tooltip");
  if (!tooltipEl) return;

  const mRect = tooltipEl.getBoundingClientRect();
  const PAD = 8;

  let top = tRect.top - mRect.height - 6;
  let left = tRect.left + (tRect.width - mRect.width) / 2;

  if (top < PAD) top = tRect.bottom + 6;
  left = Math.max(PAD, Math.min(left, globalThis.innerWidth - mRect.width - PAD));

  tooltip.x = left;
  tooltip.y = top;
  tooltip.opacity = 1;
}

export function hide(anchor?: HTMLElement) {
  if (anchor && activeAnchor !== anchor) return;
  showSeq += 1;
  activeAnchor = null;
  clearDescribedBy();
  tooltip.visible = false;
}

globalThis.addEventListener("scroll", () => hide(), { passive: true });
globalThis.addEventListener("keydown", (event) => {
  if (event.key === "Escape" && tooltip.visible) hide();
});
