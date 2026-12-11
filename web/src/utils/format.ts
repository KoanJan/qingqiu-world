/**
 * Format a file size in bytes to a human-readable string.
 * E.g., 1536 → "1.5 KB"
 */
export function formatFileSize(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

/** Display the ends of a key only when at least four characters stay private. */
export function maskApiKey(key: string): string {
  const characters = Array.from(key);
  const mask = '********';
  if (characters.length < 12) return mask;
  return characters.slice(0, 4).join('') + mask + characters.slice(-4).join('');
}
