// The agent editor: run the dry run without leaving the page, and the keys.
// The server renders everything; this only posts the form and swaps the answer
// in by id. Without it every button posts the form as usual.

const form = document.getElementById("edit-form") as HTMLFormElement | null;

if (form) {
  // Edits that are not saved: asked about before the page is left.
  let unsaved = form.hasAttribute("data-unsaved");
  let running: AbortController | undefined;
  form.closest(".editor")!.classList.add("js");

  document.addEventListener("input", (e) => {
    if ((e.target as HTMLInputElement).form === form) unsaved = true;
  });
  addEventListener("beforeunload", (e) => {
    if (unsaved) e.preventDefault();
  });

  form.addEventListener("submit", async (e) => {
    const button = e.submitter as HTMLButtonElement | null;
    if (button?.value !== "dry" && button?.value !== "fetch") {
      unsaved = false; // the next page holds what was typed
      return;
    }
    e.preventDefault();
    running?.abort();
    const mine = (running = new AbortController());
    const pane = document.getElementById("dry")!;
    pane.setAttribute("aria-busy", "true");
    try {
      const res = await fetch(form.getAttribute("action")!, {
        method: "POST",
        headers: { "X-Fragment": "1" },
        body: new URLSearchParams(new FormData(form, button) as unknown as string[][]),
        signal: mine.signal,
      });
      const got = new DOMParser().parseFromString(await res.text(), "text/html");
      if (!got.getElementById("dry")) {
        throw new Error(
          res.redirected
            ? "You are signed out. Sign in in another tab, then run again."
            : `The server answered ${res.status}. Try again.`,
        );
      }
      for (const part of got.querySelectorAll("body > [id]")) {
        document.getElementById(part.id)?.replaceWith(part);
      }
      const now = document.getElementById("dry")!;
      if (now.getBoundingClientRect().top > innerHeight - 80) now.scrollIntoView();
    } catch (err) {
      if (mine.signal.aborted) return;
      const note = document.createElement("p");
      note.className = "flash error";
      note.textContent = (err as Error).message;
      pane.prepend(note);
      pane.removeAttribute("aria-busy");
    }
  });

  document.addEventListener("keydown", (e) => {
    if (!e.ctrlKey && !e.metaKey) return;
    const what = e.key === "s" ? "save" : e.key === "Enter" ? "dry" : "";
    const button = what && document.querySelector<HTMLButtonElement>(`button[data-key="${what}"]`);
    if (!button) return;
    e.preventDefault();
    if (!e.repeat) form.requestSubmit(button);
  });
}
