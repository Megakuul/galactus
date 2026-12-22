// Browser code: shows the shared counter and changes it through the API.

const valueEl = document.querySelector<HTMLOutputElement>("#value")!;
const errorEl = document.querySelector<HTMLParagraphElement>("#error")!;

async function call(method: "GET" | "POST", step?: number): Promise<void> {
  const res = await fetch("/api/counter", {
    method,
    headers: { "content-type": "application/json" },
    body: method === "POST" ? JSON.stringify({ step }) : undefined,
  });
  const body = (await res.json()) as { value?: number; error?: string };
  errorEl.textContent = body.error ?? "";
  if (body.value !== undefined) valueEl.textContent = String(body.value);
}

for (const button of document.querySelectorAll<HTMLButtonElement>("button[data-step]")) {
  button.addEventListener("click", () => void call("POST", Number(button.dataset.step)));
}
void call("GET");
