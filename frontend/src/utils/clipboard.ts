/**
 * Safely copies text to the system clipboard, swallowing focus/permission errors
 * so callers never trigger unhandled promise rejections.
 */
export async function safeCopyToClipboard(text: string): Promise<boolean> {
  if (!text) return false;
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    return false;
  }
}
