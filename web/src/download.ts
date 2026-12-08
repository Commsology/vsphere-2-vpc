// Copied from veeam-vpc-restore@14e0e58 web/src/download.ts; changed: the comment names v2vd; the link is put in the page and the address is kept for a minute, because some browsers drop a download from a link outside the page or whose address is revoked at once (B-8 gap 5).

/** How long a download's address is kept after its link is clicked. */
const keepMs = 60_000;

function offer(filename: string, blob: Blob) {
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  a.style.display = 'none';
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), keepMs);
}

/** Offers text as a file download in the browser, without a server round trip. */
export function downloadText(filename: string, text: string, type = 'text/plain') {
  offer(filename, new Blob([text], { type }));
}

/** Offers a file v2vd sent as a download in the browser. */
export function downloadBlob(filename: string, blob: Blob) {
  offer(filename, blob);
}
