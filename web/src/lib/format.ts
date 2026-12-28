// Numbers, sizes, lengths and dates as dlish writes them.

const units = ["bytes", "KB", "MB", "GB", "TB"];

/** "6.2 GB". Decimal units, as disks are sold. */
export function bytes(size: number): string {
  const power = size < 1 ? 0 : Math.min(Math.floor(Math.log10(size) / 3), units.length - 1);
  const value = size / 1000 ** power;
  return `${power > 1 && value < 10 ? Number(value.toFixed(1)) : Math.round(value)} ${units[power]}`;
}

/** "1:12:08", as on a thumbnail. */
export function clock(seconds: number): string {
  return timestamp(seconds, false);
}

export function recordingProgress(size: number, elapsed?: number, age?: number): string {
  if (!elapsed) return bytes(size);
  const behind = age && age - elapsed > 120 ? ` of ${timestamp(age, true)}, catching up` : "";
  return `${timestamp(elapsed, true)}${behind} · ${bytes(size)}`;
}

function timestamp(seconds: number, alwaysHours: boolean): string {
  const pad = (value: number) => String(value).padStart(2, "0");
  const [h, m, s] = [Math.floor(seconds / 3600), Math.floor((seconds % 3600) / 60), Math.floor(seconds % 60)];
  return h || alwaysHours ? `${h}:${pad(m)}:${pad(s)}` : `${m}:${pad(s)}`;
}

/** "1 min 40 s", "4 min" or "2 h 14 min": two parts at most, and seconds only when it is close. */
export function timeLeft(seconds: number): string {
  const [h, m, s] = [Math.floor(seconds / 3600), Math.floor((seconds % 3600) / 60), Math.round(seconds % 60)];
  if (h) return `${h} h ${m} min`;
  if (m >= 2 || (m && !s)) return `${m} min`;
  return m ? `${m} min ${s} s` : `${s} s`;
}

/** "26 videos", "1 video", "1,284 videos". */
export function count(amount: number, one: string, many = `${one}s`): string {
  return `${amount.toLocaleString("en")} ${amount === 1 ? one : many}`;
}

/** "19 December 2026" in UTC, the date dlish files a video under. */
export function published(iso: string): string {
  return new Date(iso).toLocaleDateString("en-GB", {
    day: "numeric",
    month: "long",
    year: "numeric",
    timeZone: "UTC",
  });
}

const sameDay = (a: Date, b: Date) => a.toDateString() === b.toDateString();

function daysBefore(date: Date, days: number): Date {
  const earlier = new Date(date);
  earlier.setDate(earlier.getDate() - days);
  return earlier;
}

/** "Today", "Yesterday" or "19 December", in the reader's own time zone. */
export function dayName(iso: string, now = new Date()): string {
  const date = new Date(iso);
  if (sameDay(date, now)) return "Today";
  if (sameDay(date, daysBefore(now, 1))) return "Yesterday";
  const year = date.getFullYear() === now.getFullYear() ? undefined : "numeric";
  return date.toLocaleDateString("en-GB", { day: "numeric", month: "long", year });
}

/** "15:40", or "15:40 on 19 December" when that is not today. */
export function timeOfDay(iso: string, now = new Date()): string {
  const date = new Date(iso);
  const time = date.toLocaleTimeString("en-GB", { hour: "2-digit", minute: "2-digit" });
  if (sameDay(date, now)) return time;
  if (sameDay(date, daysBefore(now, -1))) return `${time} tomorrow`;
  return `${time} on ${date.toLocaleDateString("en-GB", { day: "numeric", month: "long" })}`;
}

/** "just now", "20 minutes ago", "3 hours ago" or "2 days ago". */
export function ago(iso: string, now = new Date()): string {
  const minutes = Math.floor((now.getTime() - new Date(iso).getTime()) / 60_000);
  if (minutes < 1) return "just now";
  if (minutes < 60) return `${count(minutes, "minute")} ago`;
  if (minutes < 48 * 60) return `${count(Math.floor(minutes / 60), "hour")} ago`;
  return `${count(Math.floor(minutes / 1440), "day")} ago`;
}

/** Days since a yt-dlp version was made. Versions are dates: 2026.12.12, or with a time after it. */
export function versionAge(version: string, now = new Date()): number | undefined {
  const [year, month, day] = version.split(".").map(Number);
  if (!year || !month || !day) return undefined;
  return Math.max(0, Math.floor((now.getTime() - Date.UTC(year, month - 1, day)) / 86_400_000));
}
