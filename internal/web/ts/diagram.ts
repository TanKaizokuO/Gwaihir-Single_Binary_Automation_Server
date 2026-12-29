// Pan, zoom and highlighting for the flow diagram. The diagram is complete
// without this script.

function setUp(box: HTMLElement): void {
  const found = box.querySelector<SVGSVGElement>(":scope > svg");
  if (!found) return;
  const svg: SVGSVGElement = found;

  const width = Number(svg.getAttribute("width"));
  const height = Number(svg.getAttribute("height"));
  const nodes = new Map<string, Element>();
  svg.querySelectorAll("[data-node]").forEach((n) => nodes.set(n.getAttribute("data-node") ?? "", n));
  const edges = Array.from(svg.querySelectorAll("[data-from]"), (el) => ({
    el,
    from: el.getAttribute("data-from") ?? "",
    to: el.getAttribute("data-to") ?? "",
  }));

  // Zoom changes the size of the picture; the box scrolls over it.
  let scale = 1;
  function zoom(next: number, x = box.clientWidth / 2, y = box.clientHeight / 2): void {
    next = Math.min(2, Math.max(0.25, next));
    const px = (box.scrollLeft + x) / scale;
    const py = (box.scrollTop + y) / scale;
    scale = next;
    svg.setAttribute("width", String(Math.round(width * scale)));
    svg.setAttribute("height", String(Math.round(height * scale)));
    box.scrollLeft = px * scale - x;
    box.scrollTop = py * scale - y;
  }

  const bar = document.createElement("div");
  bar.className = "flow-tools";
  const button = (text: string, label: string, run: () => void) => {
    const b = document.createElement("button");
    b.type = "button";
    b.textContent = text;
    b.setAttribute("aria-label", label);
    b.addEventListener("click", run);
    bar.append(b);
  };
  button("−", "Zoom out", () => zoom(scale / 1.25));
  button("+", "Zoom in", () => zoom(scale * 1.25));
  button("Fit", "Fit the diagram to the width", () => zoom(Math.min(1, box.clientWidth / width)));
  button("1:1", "Normal size", () => zoom(1));
  box.before(bar);

  // A plain wheel keeps scrolling the page; with Ctrl (or a pinch) it zooms.
  box.addEventListener(
    "wheel",
    (e) => {
      if (!e.ctrlKey) return;
      e.preventDefault();
      const r = box.getBoundingClientRect();
      zoom(scale * Math.exp(-e.deltaY / 300), e.clientX - r.left, e.clientY - r.top);
    },
    { passive: false },
  );

  // Drag the background with a mouse to pan. Touch scrolls by itself.
  let from: { x: number; y: number } | null = null;
  box.addEventListener("pointerdown", (e) => {
    if (e.pointerType !== "mouse" || e.button !== 0 || (e.target as Element).closest("a")) return;
    from = { x: e.clientX + box.scrollLeft, y: e.clientY + box.scrollTop };
    box.setPointerCapture(e.pointerId);
    box.classList.add("panning");
    e.preventDefault();
  });
  box.addEventListener("pointermove", (e) => {
    if (!from) return;
    box.scrollLeft = from.x - e.clientX;
    box.scrollTop = from.y - e.clientY;
  });
  const stop = () => {
    from = null;
    box.classList.remove("panning");
  };
  box.addEventListener("pointerup", stop);
  box.addEventListener("pointercancel", stop);

  // Highlight everything before and after the agent under the pointer.
  function reach(start: string, down: boolean, seen: Set<string>, lines: Set<Element>): void {
    const todo = [start];
    for (let id = todo.pop(); id !== undefined; id = todo.pop()) {
      for (const e of edges) {
        if ((down ? e.from : e.to) !== id) continue;
        lines.add(e.el);
        const next = down ? e.to : e.from;
        if (!seen.has(next)) {
          seen.add(next);
          todo.push(next);
        }
      }
    }
  }
  function show(id: string | null): void {
    const seen = new Set<string>();
    const lines = new Set<Element>();
    if (id !== null) {
      reach(id, true, seen, lines);
      reach(id, false, seen, lines);
      seen.add(id);
    }
    svg.classList.toggle("tracing", id !== null);
    nodes.forEach((el, key) => el.classList.toggle("near", seen.has(key)));
    edges.forEach((e) => e.el.classList.toggle("near", lines.has(e.el)));
  }
  nodes.forEach((el, id) => {
    el.addEventListener("pointerenter", () => show(id));
    el.addEventListener("pointerleave", () => show(null));
    el.addEventListener("focus", () => show(id));
    el.addEventListener("blur", () => show(null));
  });
}

document.querySelectorAll<HTMLElement>("[data-flow]").forEach(setUp);

export {};
