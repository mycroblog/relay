// SPDX-License-Identifier: AGPL-3.0-only
import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

export default defineConfig({
  base: "/admin/",
  plugins: [react()],
  // The relay's Content-Security-Policy allows no data: scripts or styles.
  build: { outDir: "dist", emptyOutDir: true, assetsInlineLimit: 0 },
});
