// A destination drawn as folders, so a long path can be read at a glance.
import type { Destination } from "../api/gen/api";

export function FolderTree({ destination }: { destination: Destination }) {
  const lines = [destination.root, ...destination.folders].map((folder) => `${folder}/`);
  return (
    <ul className="font-mono text-[13px] leading-[1.75]">
      {[...lines, destination.file_name].map((line, depth) => (
        <li key={line} className="wrap-anywhere last:font-bold" style={{ paddingLeft: depth * 18 }}>
          {line}
        </li>
      ))}
    </ul>
  );
}
