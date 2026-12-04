import { fileURLToPath } from "node:url"
import { defineConfig, type Plugin } from "vite"
import react from "@vitejs/plugin-react"
import tailwindcss from "@tailwindcss/vite"

// Each mode builds one page into the folder whose Go code embeds it.
const pages: Record<string, string> = { kv: "../kv/studio", pg: "../cmd/weave" }

// The Go handlers serve one embedded file, so the script and the styles go inline into it.
function inline(): Plugin {
  return {
    name: "inline",
    enforce: "post",
    generateBundle(_, bundle) {
      for (const html of Object.values(bundle)) {
        if (html.type !== "asset" || !html.fileName.endsWith(".html")) continue
        let page = String(html.source)
        for (const [name, file] of Object.entries(bundle)) {
          if (file === html) continue
          const code = file.type === "chunk" ? file.code : String(file.source)
          const ref = new RegExp(`<(script|link)[^>]*(src|href)="/${name.replace(/[.]/g, "\\.")}"[^>]*>(</script>)?`)
          // A file the page does not link (a lazy chunk, an asset) would be lost from the single file.
          if (!ref.test(page)) throw new Error(`${name} is not linked from ${html.fileName}, so it cannot be inlined`)
          if (name.endsWith(".js")) page = page.replace(ref, () => `<script type="module">${code.replaceAll("</script", "<\\/script")}</script>`)
          else page = page.replace(ref, () => `<style>${code.replaceAll("</style", "<\\/style")}</style>`)
          delete bundle[name]
        }
        html.source = page
        html.fileName = "studio.html"
      }
    },
  }
}

export default defineConfig(({ mode }) => {
  if (!pages[mode]) throw new Error(`build with --mode ${Object.keys(pages).join(" or ")}`)
  return {
    plugins: [react(), tailwindcss(), inline()],
    resolve: { alias: { "@": fileURLToPath(new URL(".", import.meta.url)) } },
    build: {
      outDir: pages[mode],
      emptyOutDir: false, // the folder holds Go code
      assetsInlineLimit: Infinity,
      cssCodeSplit: false,
      modulePreload: false,
      rollupOptions: { input: `${mode}.html`, output: { codeSplitting: false } },
    },
  }
})
