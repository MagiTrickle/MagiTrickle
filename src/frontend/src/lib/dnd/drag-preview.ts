export type DragPreviewOptions = {
  sourceEl: HTMLElement;
  label: string;
  gripSelector: string;
  color?: string;
  count?: number;
  gripPosition?: "start" | "end";
};

export function createDragPreview({
  sourceEl,
  label,
  gripSelector,
  color,
  count,
  gripPosition = "end",
}: DragPreviewOptions): HTMLElement {
  const badge = document.createElement("div");
  badge.style.cssText =
    "position:fixed;top:-1000px;left:-1000px;pointer-events:none;z-index:2147483647;transform:translateZ(0);font:600 13px/1.2 var(--font, -apple-system, system-ui, Segoe UI, Roboto, sans-serif);color:var(--text,#e5e7eb);";

  const inner = document.createElement("div");
  inner.style.cssText =
    "display:flex;align-items:center;gap:.55rem;padding:.42rem .7rem;border-radius:.7rem;background:var(--bg-light,rgba(30,30,36,.92));border:1px solid var(--bg-light-extra,rgba(255,255,255,.12));box-shadow:0 6px 18px rgba(0,0,0,.35);backdrop-filter:saturate(120%) blur(6px);";

  const appendGrip = () => {
    const gripClone = sourceEl.querySelector(gripSelector)?.cloneNode(true) as HTMLElement | null;
    if (gripClone) {
      gripClone.style.cssText +=
        gripPosition === "end"
          ? "opacity:.9;display:flex;align-items:center;margin-left:.25rem;"
          : "opacity:.85;display:flex;align-items:center;";
      inner.appendChild(gripClone);
    } else if (gripPosition === "start") {
      const dots = document.createElement("span");
      dots.textContent = "⋮⋮";
      dots.style.letterSpacing = "2px";
      dots.style.opacity = "0.85";
      inner.appendChild(dots);
    }
  };

  if (gripPosition === "start") appendGrip();

  if (color !== undefined) {
    const colorBadge = document.createElement("span");
    colorBadge.style.cssText =
      "display:inline-block;width:10px;height:10px;border-radius:999px;box-shadow:0 0 0 1px rgba(255,255,255,.25) inset;";
    colorBadge.style.background = color || "#888";
    inner.appendChild(colorBadge);
  }

  const title = document.createElement("span");
  title.textContent = label;
  title.style.cssText =
    "max-width:240px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;";
  inner.appendChild(title);

  if (count !== undefined) {
    const cnt = document.createElement("span");
    cnt.textContent = `• ${count}`;
    cnt.style.opacity = "0.8";
    inner.appendChild(cnt);
  }

  if (gripPosition === "end") appendGrip();

  badge.appendChild(inner);
  document.body.appendChild(badge);
  return badge;
}
