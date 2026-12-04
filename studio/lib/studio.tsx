import { StrictMode, useEffect, useState, type ReactNode } from "react"
import { createRoot } from "react-dom/client"
import { Toaster, toast } from "@/components/ui/toast"
import { Label } from "@/components/ui/label"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog"
import "@/index.css"

// sessionStorage keeps the token and the page's lists for this tab, so a reload still works. If storage is disabled
// or full, the page works as before and starts empty after a reload.
const store = {
  get: (k: string) => {
    try {
      return sessionStorage.getItem(k)
    } catch {
      return null
    }
  },
  set: (k: string, v: string) => {
    try {
      sessionStorage.setItem(k, v)
    } catch {
      // Full or disabled: nothing is kept.
    }
  },
  del: (k: string) => {
    try {
      sessionStorage.removeItem(k)
    } catch {
      // Disabled: nothing was kept.
    }
  },
}

// The server prints the token in the URL. It is kept for this tab only, and it is taken out of the address bar and history.
const tokenKey = "weave-studio-token"
const cachePrefix = "weave-studio:"
const fromURL = new URLSearchParams(location.search).get("token")
if (fromURL) store.set(tokenKey, fromURL)
history.replaceState(null, "", "/")
const token = store.get(tokenKey) || ""

// Lists cached by an earlier run of the studio do not match this one, so drop them.
try {
  for (let i = sessionStorage.length - 1; i >= 0; i--) {
    const k = sessionStorage.key(i) ?? ""
    if (k.startsWith(cachePrefix) && !k.startsWith(cachePrefix + token + ":")) sessionStorage.removeItem(k)
  }
} catch {
  // Disabled: nothing to drop.
}

export async function api<T = unknown>(method: string, path: string, body?: unknown): Promise<T> {
  const res = await fetch(path, {
    method,
    headers: { "X-Weave-Token": token, "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  if (res.status === 401) {
    // The token belongs to one run of the studio. After a restart it is useless, so forget it.
    store.del(tokenKey)
    throw new Error("This studio is not running any more, or the link is wrong. Start it again and open the new link.")
  }
  const data = await res.json().catch(() => ({ error: res.statusText }))
  if (!res.ok) throw new Error(data.error || res.statusText)
  return data
}

export const fail = (e: unknown) =>
  toast.add({ type: "error", title: "Something went wrong", description: e instanceof Error ? e.message : String(e), timeout: 8000 })

// useSessionState works like useState, but the value survives a reload of this tab.
export function useSessionState<T>(name: string, initial: T) {
  const id = cachePrefix + token + ":" + name
  const [value, setValue] = useState<T>(() => {
    const raw = store.get(id)
    try {
      return raw === null ? initial : (JSON.parse(raw) as T)
    } catch {
      return initial
    }
  })
  useEffect(() => {
    if (value === undefined) store.del(id)
    else store.set(id, JSON.stringify(value))
  }, [id, value])
  return [value, setValue] as const
}

export const done = (title: string) => toast.add({ type: "success", title, timeout: 2500 })

export const Null = () => <span className="text-muted-foreground italic">NULL</span>

// DataTable is a plain bordered table; cells are given as nodes so callers can add badges and buttons.
export function DataTable({ head, rows }: { head: ReactNode[]; rows: ReactNode[][] }) {
  return (
    <div className="rounded-lg border bg-card">
      <Table>
        <TableHeader>
          <TableRow>
            {head.map((h, i) => (
              <TableHead key={i} className="text-muted-foreground">
                {h}
              </TableHead>
            ))}
          </TableRow>
        </TableHeader>
        <TableBody>
          {rows.map((row, i) => (
            <TableRow key={i}>
              {row.map((cell, j) => (
                <TableCell key={j} className="max-w-[40rem] py-2 align-top break-words whitespace-pre-wrap">
                  {cell}
                </TableCell>
              ))}
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  )
}

// TreeItem is one row of a sidebar tree. icon may hold a chevron and an icon; their svgs are sized here.
export function TreeItem(props: {
  depth: number
  icon: ReactNode
  label: ReactNode
  extra?: ReactNode
  title?: string
  current?: boolean
  expanded?: boolean
  onClick: () => void
}) {
  return (
    <button
      aria-current={props.current}
      aria-expanded={props.expanded}
      title={props.title}
      onClick={props.onClick}
      style={{ paddingLeft: 6 + props.depth * 14 }}
      className="flex w-full items-center gap-1.5 rounded-md py-1 pr-2 text-left text-sm hover:bg-muted aria-[current=true]:bg-muted aria-[current=true]:font-medium [&>svg]:size-3.5 [&>svg]:shrink-0 [&>svg]:text-muted-foreground"
    >
      {props.icon}
      <span className="min-w-0 flex-1 truncate">{props.label}</span>
      {props.extra}
    </button>
  )
}

type Question ={ title: string; action: string; done: (ok: boolean) => void }
let openQuestion: (q: Question) => void = () => {}

// ask shows a confirm dialog and resolves to whether the user went ahead.
export const ask = (title: string, action: string) => new Promise<boolean>((done) => openQuestion({ title, action, done }))

function Confirm() {
  const [q, setQ] = useState<Question>()
  const [open, setOpen] = useState(false)
  openQuestion = (next) => (setQ(next), setOpen(true))
  const answer = (ok: boolean) => (q?.done(ok), setOpen(false))
  return (
    <AlertDialog open={open} onOpenChange={(o) => !o && answer(false)}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>{q?.title}</AlertDialogTitle>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel>Cancel</AlertDialogCancel>
          <AlertDialogAction variant="destructive" onClick={() => answer(true)}>
            {q?.action}
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}

export function Field({ id, label, children }: { id: string; label: ReactNode; children: ReactNode }) {
  return (
    <div className="grid gap-1.5">
      <Label htmlFor={id} className="text-xs font-normal text-muted-foreground">
        {label}
      </Label>
      {children}
    </div>
  )
}

export function mount(page: ReactNode) {
  createRoot(document.getElementById("root")!).render(
    <StrictMode>
      <Toaster>
        {page}
        <Confirm />
      </Toaster>
    </StrictMode>
  )
}
