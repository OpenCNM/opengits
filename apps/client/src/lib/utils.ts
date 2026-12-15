import { type ClassValue, clsx } from "clsx";
import { extendTailwindMerge } from "tailwind-merge";

// Register custom @theme font-size tokens so twMerge keeps them distinct from text-theme-* colors.
const customTwMerge = extendTailwindMerge({
 extend: {
  classGroups: {
   "font-size": [{ text: ["nano", "micro", "compact", "caption"] }],
  },
 },
});

export function cn(...inputs: ClassValue[]): string {
 return customTwMerge(clsx(inputs));
}
