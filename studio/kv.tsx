import { useEffect, useRef, useState, type ReactNode } from "react"
import {
  ChevronDownIcon,
  ChevronRightIcon,
  FolderIcon,
  KeyRoundIcon,
  PencilIcon,
  PlusIcon,
  RefreshCwIcon,
  SaveIcon,
  SearchIcon,
  TerminalIcon,
  TimerIcon,
  Trash2Icon,
} from "lucide-react"
import { api, ask, DataTable, done, fail, Field, mount, TreeItem, useSessionState } from "@/lib/studio"
import { cn } from "@/lib/utils"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Input } from "@/components/ui/input"
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select"
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { Textarea } from "@/components/ui/textarea"

type Encoded = { enc: "text" | "base64"; v: string }
type KeyInfo = { key: string; type: string; ttlMs: number }
type Value = KeyInfo & { value: any } // the shape depends on type
type Op = (body: Record<string, unknown>, message: string) => Promise<boolean>
type Tree = { name: string; path: string; leaves: KeyInfo[]; dirs: Map<string, Tree>; count: number }

const types = ["string", "hash", "list", "set", "zset", "stream"]
const text = (v = ""): Encoded => ({ enc: "text", v })
const shown = (e: Encoded) => (e.enc === "base64" ? "base64: " + e.v : e.v)
const ttlText = (ms: number) => (ms < 0 ? "No expiry" : `Expires in ${Math.ceil(ms / 1000)}s`)
const errText = (e: unknown) => (e instanceof Error ? e.message : String(e))

// Groups keys into folders on ":", as Redis key names usually are.
function build(keys: KeyInfo[]): Tree {
  const root: Tree = { name: "", path: "", leaves: [], dirs: new Map(), count: keys.length }
  for (const k of keys) {
    let n = root
    for (const part of k.key.split(":").slice(0, -1)) {
      if (!n.dirs.has(part)) n.dirs.set(part, { name: part, path: n.path + part + ":", leaves: [], dirs: new Map(), count: 0 })
      n = n.dirs.get(part)!
      n.count++
    }
    n.leaves.push(k)
  }
  return root
}

// Parses "field=value" lines into stream entry fields.
function fieldLines(s: string): Record<string, Encoded> {
  const out: Record<string, Encoded> = {}
  for (const line of s.split("\n").filter((l) => l.trim())) {
    const i = line.indexOf("=")
    if (i < 0) throw new Error(`"${line}" needs the form field=value`)
    out[line.slice(0, i).trim()] = text(line.slice(i + 1))
  }
  return out
}

const typeColor: Record<string, string> = {
  string: "bg-sky-500/15 text-sky-700 dark:text-sky-300",
  hash: "bg-violet-500/15 text-violet-700 dark:text-violet-300",
  list: "bg-emerald-500/15 text-emerald-700 dark:text-emerald-300",
  set: "bg-amber-500/15 text-amber-700 dark:text-amber-300",
  zset: "bg-rose-500/15 text-rose-700 dark:text-rose-300",
  stream: "bg-teal-500/15 text-teal-700 dark:text-teal-300",
}

const TypeBadge = ({ type }: { type: string }) => (
  <span className={cn("rounded px-1.5 py-0.5 text-[0.7rem] leading-none font-medium uppercase", typeColor[type] ?? "bg-muted")}>{type}</span>
)

function Studio() {
  // Kept in sessionStorage, so a reload shows the same list, selection and tab at once. The list is fetched again below.
  const [prefix, setPrefix] = useSessionState("prefix", "")
  const [keys, setKeys] = useSessionState<KeyInfo[] | undefined>("keys", undefined)
  const [next, setNext] = useSessionState("next", "")
  const [current, setCurrent] = useSessionState<string | undefined>("current", undefined)
  const [closedList, setClosedList] = useSessionState<string[]>("closed", [])
  const [tab, setTab] = useSessionState("tab", "browser")
  const [creating, setCreating] = useState(false)
  const [loading, setLoading] = useState(false)
  const closed = new Set(closedList)

  async function search(more = false) {
    setLoading(true)
    try {
      const q = new URLSearchParams({ prefix, after: more ? next : "", limit: "500" })
      const data = await api<{ keys: KeyInfo[]; next: string }>("GET", "/api/keys?" + q)
      setKeys((old) => (more ? [...(old ?? []), ...data.keys] : data.keys))
      setNext(data.next)
    } catch (e) {
      fail(e)
    } finally {
      setLoading(false)
    }
  }

  // An empty prefix lists every key, so the tree is full before the user types anything.
  useEffect(() => {
    search()
  }, [])

  const open = (k: string) => {
    setCurrent(k)
    setTab("browser")
  }
  const gone = () => {
    setCurrent(undefined)
    search()
  }
  const toggle = (p: string) => setClosedList((c) => (c.includes(p) ? c.filter((x) => x !== p) : [...c, p]))

  const branch = (n: Tree, depth: number): ReactNode => (
    <>
      {[...n.dirs.values()]
        .sort((a, b) => a.name.localeCompare(b.name))
        .map((d) => (
          <div key={d.path}>
            <TreeItem
              depth={depth}
              expanded={!closed.has(d.path)}
              onClick={() => toggle(d.path)}
              title={d.path + "*"}
              icon={
                <>
                  {closed.has(d.path) ? <ChevronRightIcon /> : <ChevronDownIcon />}
                  <FolderIcon />
                </>
              }
              label={d.name || "(empty)"}
              extra={<span className="text-xs text-muted-foreground tabular-nums">{d.count}</span>}
            />
            {!closed.has(d.path) && branch(d, depth + 1)}
          </div>
        ))}
      {n.leaves.map((k) => (
        <TreeItem
          key={k.key}
          depth={depth}
          current={current === k.key}
          onClick={() => open(k.key)}
          title={k.key}
          icon={
            <>
              <span className="size-3.5 shrink-0" />
              <KeyRoundIcon />
            </>
          }
          label={<span className="font-mono">{k.key.slice(n.path.length) || "(empty)"}</span>}
          extra={<TypeBadge type={k.type} />}
        />
      ))}
    </>
  )

  return (
    <div className="grid h-screen grid-cols-[20rem_1fr]">
      <aside className="flex min-h-0 flex-col gap-3 border-r bg-card/60 p-3">
        <h1 className="flex items-center gap-2 px-1 font-heading font-medium">
          <KeyRoundIcon className="size-4 text-brand" /> weave kv studio
        </h1>
        <form
          className="flex gap-2"
          onSubmit={(e) => {
            e.preventDefault()
            search()
          }}
        >
          <Input value={prefix} onChange={(e) => setPrefix(e.target.value)} placeholder="Key prefix" aria-label="Key prefix" />
          <Button type="submit" variant="outline" size="icon" aria-label="Search">
            <SearchIcon />
          </Button>
          <Button type="button" variant="outline" size="icon" aria-label="Refresh keys" title="Refresh keys" disabled={loading} onClick={() => search()}>
            <RefreshCwIcon className={loading ? "animate-spin" : undefined} />
          </Button>
        </form>
        <Button variant="outline" onClick={() => setCreating(true)}>
          <PlusIcon /> New key
        </Button>
        <nav aria-label="Keys" className="-mx-1 min-h-0 flex-1 overflow-auto">
          {keys && branch(build(keys), 0)}
          {keys?.length === 0 && <p className="px-2 py-1.5 text-sm text-muted-foreground">No keys match.</p>}
        </nav>
        <div className="flex items-center justify-between gap-2 px-1 text-xs text-muted-foreground">
          {keys && `${keys.length} keys${next ? " loaded" : ""}`}
          {next && (
            <Button variant="ghost" size="xs" onClick={() => search(true)}>
              Load more
            </Button>
          )}
        </div>
      </aside>
      <main className="flex min-w-0 flex-col">
        <header className="flex items-center border-b px-4 py-2">
          <Tabs value={tab} onValueChange={(v) => setTab(String(v))}>
            <TabsList>
              <TabsTrigger value="browser">
                <KeyRoundIcon /> Browser
              </TabsTrigger>
              <TabsTrigger value="console">
                <TerminalIcon /> Console
              </TabsTrigger>
            </TabsList>
          </Tabs>
        </header>
        {tab === "browser" &&
          (current ? (
            <KeyPanel key={current} name={current} onGone={gone} />
          ) : (
            <Empty>
              <EmptyHeader>
                <EmptyMedia variant="icon">
                  <KeyRoundIcon />
                </EmptyMedia>
                <EmptyTitle>No key open</EmptyTitle>
                <EmptyDescription>Pick a key from the tree, or create one.</EmptyDescription>
              </EmptyHeader>
            </Empty>
          ))}
        {/* Kept mounted so the log survives switching tabs. */}
        <Console hidden={tab !== "console"} />
      </main>
      {creating && (
        <NewKey
          onClose={() => setCreating(false)}
          onCreated={(k) => {
            setCreating(false)
            search()
            open(k)
          }}
        />
      )}
    </div>
  )
}

function KeyPanel({ name, onGone }: { name: string; onGone: () => void }) {
  const [v, setV] = useState<Value>()
  const [ttlOpen, setTtlOpen] = useState(false)

  async function load() {
    try {
      setV(await api<Value>("GET", "/api/key?key=" + encodeURIComponent(name)))
    } catch (e) {
      // Removing the last member of a hash, set, list or zset removes the key.
      if (!errText(e).includes("no such key")) return fail(e)
      done(`${name} no longer exists`)
      onGone()
    }
  }

  useEffect(() => {
    load()
  }, [])

  const op: Op = async (body, message) => {
    try {
      await api("POST", "/api/op", { key: name, ...body })
      done(message)
      await load()
      return true
    } catch (e) {
      fail(e)
      return false
    }
  }

  async function remove() {
    if (!(await ask(`Delete ${name}?`, "Delete"))) return
    try {
      await api("DELETE", "/api/key?key=" + encodeURIComponent(name))
      done("Key deleted")
      onGone()
    } catch (e) {
      fail(e)
    }
  }

  if (!v) return null
  const Editor = { string: StringEditor, hash: HashEditor, list: ListEditor, set: SetEditor, zset: ZSetEditor, stream: StreamEditor }[v.type]
  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="flex flex-wrap items-center gap-2 border-b px-4 py-2.5">
        <TypeBadge type={v.type} />
        <h2 className="mr-auto min-w-0 font-mono text-sm font-medium break-all">{v.key}</h2>
        <span className="text-sm text-muted-foreground">{ttlText(v.ttlMs)}</span>
        <Button variant="outline" size="sm" onClick={() => setTtlOpen(true)}>
          <TimerIcon /> TTL
        </Button>
        <Button variant="outline" size="sm" onClick={load}>
          <RefreshCwIcon /> Refresh
        </Button>
        <Button variant="destructive" size="sm" onClick={remove}>
          <Trash2Icon /> Delete
        </Button>
      </div>
      <div className="min-h-0 flex-1 overflow-auto p-4">{Editor && <Editor v={v} op={op} reload={load} />}</div>
      {ttlOpen && (
        <TtlDialog
          ttlMs={v.ttlMs}
          onClose={() => setTtlOpen(false)}
          onSet={async (s) => (await op({ op: "expire", ttlSeconds: s }, s ? "Expiry set" : "Expiry removed")) && setTtlOpen(false)}
        />
      )}
    </div>
  )
}

type EditorProps = { v: Value; op: Op; reload: () => void }

function ValueInput({ id, value, onChange, multiline, className }: { id?: string; value: Encoded; onChange: (v: Encoded) => void; multiline?: boolean; className?: string }) {
  const Control = multiline ? Textarea : Input
  return (
    <div className="flex items-start gap-2">
      <Control
        id={id}
        spellCheck={false}
        className={cn("font-mono", className)}
        value={value.v}
        onChange={(e: { target: { value: string } }) => onChange({ ...value, v: e.target.value })}
      />
      <NativeSelect aria-label="Encoding" value={value.enc} onChange={(e) => onChange({ ...value, enc: e.target.value as Encoded["enc"] })}>
        <NativeSelectOption value="text">text</NativeSelectOption>
        <NativeSelectOption value="base64">base64</NativeSelectOption>
      </NativeSelect>
    </div>
  )
}

function AddForm({ title, children, actions }: { title: string; children: ReactNode; actions: ReactNode }) {
  return (
    <form className="mt-4 grid gap-3 rounded-lg border bg-card p-3" onSubmit={(e) => e.preventDefault()}>
      <h3 className="text-sm font-medium">{title}</h3>
      <div className="grid gap-3 sm:auto-cols-fr sm:grid-flow-col">{children}</div>
      <div className="flex flex-wrap gap-2">{actions}</div>
    </form>
  )
}

function RowActions({ onEdit, onDelete }: { onEdit?: () => void; onDelete: () => void }) {
  return (
    <div className="flex justify-end gap-0.5">
      {onEdit && (
        <Button variant="ghost" size="icon-xs" aria-label="Edit" onClick={onEdit}>
          <PencilIcon />
        </Button>
      )}
      <Button variant="ghost" size="icon-xs" aria-label="Remove" className="hover:text-destructive" onClick={onDelete}>
        <Trash2Icon />
      </Button>
    </div>
  )
}

function StringEditor({ v, reload }: EditorProps) {
  const [val, setVal] = useState<Encoded>(v.value)
  useEffect(() => {
    setVal(v.value)
  }, [v])
  const changed = val.v !== v.value.v || val.enc !== v.value.enc

  async function save() {
    try {
      // Keep the key's TTL: a write with ttlSeconds 0 would clear it.
      await api("PUT", "/api/key", { key: v.key, value: val, ttlSeconds: v.ttlMs > 0 ? Math.ceil(v.ttlMs / 1000) : 0 })
      done("Saved")
      reload()
    } catch (e) {
      fail(e)
    }
  }

  return (
    <div className="grid gap-2">
      <ValueInput multiline value={val} onChange={setVal} className="min-h-64" />
      <div className="flex gap-2">
        <Button size="sm" disabled={!changed} onClick={save}>
          <SaveIcon /> Save
        </Button>
        <Button size="sm" variant="ghost" disabled={!changed} onClick={() => setVal(v.value)}>
          Discard changes
        </Button>
      </div>
    </div>
  )
}

function HashEditor({ v, op }: EditorProps) {
  const [field, setField] = useState("")
  const [val, setVal] = useState(text())
  const entries = Object.entries(v.value as Record<string, Encoded>).sort(([a], [b]) => a.localeCompare(b))
  return (
    <>
      <DataTable
        head={["Field", "Value", ""]}
        rows={entries.map(([f, e]) => [
          <span className="font-mono">{f}</span>,
          <span className="font-mono">{shown(e)}</span>,
          <RowActions
            onEdit={() => (setField(f), setVal(e))}
            onDelete={async () => (await ask(`Delete field ${f}?`, "Delete")) && op({ op: "hdel", field: f }, "Field deleted")}
          />,
        ])}
      />
      <AddForm
        title="Set a field"
        actions={
          <Button size="sm" type="submit" onClick={async () => (await op({ op: "hset", field, value: val }, "Field saved")) && (setField(""), setVal(text()))}>
            <SaveIcon /> Set field
          </Button>
        }
      >
        <Field id="hash-field" label="Field">
          <Input id="hash-field" className="font-mono" value={field} onChange={(e) => setField(e.target.value)} />
        </Field>
        <Field id="hash-value" label="Value">
          <ValueInput id="hash-value" value={val} onChange={setVal} />
        </Field>
      </AddForm>
    </>
  )
}

function SetEditor({ v, op }: EditorProps) {
  const [val, setVal] = useState(text())
  return (
    <>
      <DataTable
        head={["Member", ""]}
        rows={(v.value as Encoded[]).map((e) => [
          <span className="font-mono">{shown(e)}</span>,
          <RowActions onDelete={async () => (await ask(`Remove ${shown(e)}?`, "Remove")) && op({ op: "srem", value: e }, "Member removed")} />,
        ])}
      />
      <AddForm
        title="Add a member"
        actions={
          <Button size="sm" type="submit" onClick={async () => (await op({ op: "sadd", value: val }, "Member added")) && setVal(text())}>
            <PlusIcon /> Add member
          </Button>
        }
      >
        <Field id="set-member" label="Member">
          <ValueInput id="set-member" value={val} onChange={setVal} />
        </Field>
      </AddForm>
    </>
  )
}

function ZSetEditor({ v, op }: EditorProps) {
  const [score, setScore] = useState("0")
  const [val, setVal] = useState(text())
  async function add() {
    if (!Number.isFinite(Number(score)) || !score.trim()) return fail("The score must be a number.")
    if (await op({ op: "zadd", value: val, score: Number(score) }, "Member saved")) setVal(text())
  }
  return (
    <>
      <DataTable
        head={["Score", "Member", ""]}
        rows={(v.value as { score: number; member: Encoded }[]).map((m) => [
          <span className="tabular-nums">{m.score}</span>,
          <span className="font-mono">{shown(m.member)}</span>,
          <RowActions
            onEdit={() => (setScore(String(m.score)), setVal(m.member))}
            onDelete={async () => (await ask(`Remove ${shown(m.member)}?`, "Remove")) && op({ op: "zrem", value: m.member }, "Member removed")}
          />,
        ])}
      />
      <AddForm
        title="Add a member, or change a member's score"
        actions={
          <Button size="sm" type="submit" onClick={add}>
            <SaveIcon /> Save member
          </Button>
        }
      >
        <Field id="zset-score" label="Score">
          <Input id="zset-score" type="number" step="any" value={score} onChange={(e) => setScore(e.target.value)} />
        </Field>
        <Field id="zset-member" label="Member">
          <ValueInput id="zset-member" value={val} onChange={setVal} />
        </Field>
      </AddForm>
    </>
  )
}

function ListEditor({ v, op }: EditorProps) {
  const [val, setVal] = useState(text())
  const push = async (side: "lpush" | "rpush") => (await op({ op: side, value: val }, "Pushed")) && setVal(text())
  const pop = async (side: "lpop" | "rpop") =>
    (await ask(`Remove the ${side === "lpop" ? "first" : "last"} item?`, "Remove")) && op({ op: side }, "Removed")
  return (
    <>
      <DataTable head={["#", "Value"]} rows={(v.value as Encoded[]).map((e, i) => [<span className="text-muted-foreground tabular-nums">{i}</span>, <span className="font-mono">{shown(e)}</span>])} />
      <AddForm
        title="Lists change at their ends: push adds an item, pop removes one"
        actions={
          <>
            <Button size="sm" type="submit" onClick={() => push("rpush")}>
              <PlusIcon /> Push to end
            </Button>
            <Button size="sm" variant="outline" type="button" onClick={() => push("lpush")}>
              <PlusIcon /> Push to start
            </Button>
            <Button size="sm" variant="destructive" type="button" className="ml-auto" onClick={() => pop("lpop")}>
              Pop first
            </Button>
            <Button size="sm" variant="destructive" type="button" onClick={() => pop("rpop")}>
              Pop last
            </Button>
          </>
        }
      >
        <Field id="list-value" label="Value">
          <ValueInput id="list-value" value={val} onChange={setVal} />
        </Field>
      </AddForm>
    </>
  )
}

function StreamEditor({ v, op }: EditorProps) {
  const [lines, setLines] = useState("")
  async function add() {
    try {
      if (await op({ op: "xadd", fields: fieldLines(lines) }, "Entry added")) setLines("")
    } catch (e) {
      fail(e)
    }
  }
  return (
    <>
      <DataTable
        head={["ID", "Fields"]}
        rows={(v.value as { id: string; fields: Record<string, Encoded> }[]).map((e) => [
          <span className="font-mono">{e.id}</span>,
          <span className="font-mono">
            {Object.entries(e.fields)
              .map(([f, x]) => f + "=" + shown(x))
              .join("\n")}
          </span>,
        ])}
      />
      <AddForm
        title="Add an entry (streams are append-only)"
        actions={
          <Button size="sm" type="submit" onClick={add}>
            <PlusIcon /> Add entry
          </Button>
        }
      >
        <Field id="stream-fields" label="One field=value per line">
          <Textarea id="stream-fields" className="min-h-24 font-mono" spellCheck={false} value={lines} onChange={(e) => setLines(e.target.value)} />
        </Field>
      </AddForm>
    </>
  )
}

function TtlDialog({ ttlMs, onClose, onSet }: { ttlMs: number; onClose: () => void; onSet: (seconds: number) => void }) {
  const [s, setS] = useState(String(ttlMs > 0 ? Math.ceil(ttlMs / 1000) : 3600))
  const set = () => (Number(s) >= 1 ? onSet(Math.floor(Number(s))) : fail("Enter a number of seconds, 1 or more."))
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-sm">
        <DialogHeader>
          <DialogTitle>Expiry</DialogTitle>
          <DialogDescription>{ttlText(ttlMs)}.</DialogDescription>
        </DialogHeader>
        <Field id="ttl" label="Seconds until the key expires">
          <Input id="ttl" type="number" min="1" value={s} onChange={(e) => setS(e.target.value)} onKeyDown={(e) => e.key === "Enter" && set()} />
        </Field>
        <DialogFooter>
          {ttlMs >= 0 && (
            <Button variant="outline" className="mr-auto" onClick={() => onSet(0)}>
              Remove expiry
            </Button>
          )}
          <Button onClick={set}>Set expiry</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function NewKey({ onClose, onCreated }: { onClose: () => void; onCreated: (key: string) => void }) {
  const [key, setKey] = useState("")
  const [type, setType] = useState("string")
  const [field, setField] = useState("")
  const [score, setScore] = useState("0")
  const [val, setVal] = useState(text())
  const [ttl, setTtl] = useState("0")

  async function create() {
    if (!key) return fail("A key is needed.")
    try {
      const found = await api<{ keys: KeyInfo[] }>("GET", "/api/keys?limit=1&prefix=" + encodeURIComponent(key))
      const other = found.keys.find((k) => k.key === key)
      if (other && type !== "string") throw new Error(`${key} already exists, as a ${other.type}. Open it to change it.`)
      if (other && !(await ask(`${key} already exists, as a ${other.type}. Replace it with a string?`, "Replace"))) return
      const ttlSeconds = Math.max(0, Math.floor(Number(ttl) || 0))
      if (type === "string") {
        await api("PUT", "/api/key", { key, value: val, ttlSeconds })
      } else {
        const first =
          type === "hash"
            ? { op: "hset", field, value: val }
            : type === "list"
              ? { op: "rpush", value: val }
              : type === "set"
                ? { op: "sadd", value: val }
                : type === "zset"
                  ? { op: "zadd", value: val, score: Number(score) || 0 }
                  : { op: "xadd", fields: fieldLines(val.v) }
        await api("POST", "/api/op", { key, ...first })
        if (ttlSeconds) await api("POST", "/api/op", { key, op: "expire", ttlSeconds })
      }
      done(`Created ${key}`)
      onCreated(key)
    } catch (e) {
      fail(e)
    }
  }

  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>New key</DialogTitle>
          <DialogDescription>Redis stores a key once it has a value, so a new key starts with its first one.</DialogDescription>
        </DialogHeader>
        <div className="grid gap-3">
          <div className="grid grid-cols-[1fr_auto] gap-3">
            <Field id="new-key" label="Key">
              <Input id="new-key" className="font-mono" value={key} onChange={(e) => setKey(e.target.value)} placeholder="user:1:profile" />
            </Field>
            <Field id="new-type" label="Type">
              <NativeSelect id="new-type" value={type} onChange={(e) => setType(e.target.value)}>
                {types.map((t) => (
                  <NativeSelectOption key={t} value={t}>
                    {t}
                  </NativeSelectOption>
                ))}
              </NativeSelect>
            </Field>
          </div>
          {type === "hash" && (
            <Field id="new-field" label="Field">
              <Input id="new-field" className="font-mono" value={field} onChange={(e) => setField(e.target.value)} />
            </Field>
          )}
          {type === "zset" && (
            <Field id="new-score" label="Score">
              <Input id="new-score" type="number" step="any" value={score} onChange={(e) => setScore(e.target.value)} />
            </Field>
          )}
          {type === "stream" ? (
            <Field id="new-value" label="First entry: one field=value per line">
              <Textarea id="new-value" className="min-h-24 font-mono" spellCheck={false} value={val.v} onChange={(e) => setVal(text(e.target.value))} />
            </Field>
          ) : (
            <Field id="new-value" label={{ string: "Value", hash: "Value", list: "First item", set: "First member", zset: "First member" }[type]}>
              <ValueInput id="new-value" multiline={type === "string"} className={type === "string" ? "min-h-28" : undefined} value={val} onChange={setVal} />
            </Field>
          )}
          <Field id="new-ttl" label="TTL in seconds, 0 for no expiry">
            <Input id="new-ttl" type="number" min="0" value={ttl} onChange={(e) => setTtl(e.target.value)} />
          </Field>
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            Cancel
          </Button>
          <Button onClick={create}>Create</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function Console({ hidden }: { hidden: boolean }) {
  const [log, setLog] = useState<{ cmd: string; out: string; error?: boolean }[]>([])
  const [line, setLine] = useState("")
  const [history, setHistory] = useState<{ items: string[]; at: number }>({ items: [], at: 0 })
  const end = useRef<HTMLDivElement>(null)

  // A block body: newer browsers return a Promise from scrollIntoView, which React would call as a cleanup.
  useEffect(() => {
    end.current?.scrollIntoView({ block: "end" })
  }, [log])

  async function run() {
    const cmd = line.trim()
    if (!cmd) return
    setLine("")
    setHistory((h) => ({ items: [...h.items, cmd], at: h.items.length + 1 }))
    if (/^clear$/i.test(cmd)) return setLog([])
    try {
      const r = await api<{ out: string }>("POST", "/api/command", { command: cmd })
      setLog((l) => [...l, { cmd, out: r.out }])
    } catch (e) {
      setLog((l) => [...l, { cmd, out: "(error) " + errText(e), error: true }])
    }
  }

  return (
    <div hidden={hidden} className="flex min-h-0 flex-1 flex-col">
      <div className="min-h-0 flex-1 overflow-auto p-4 font-mono text-sm">
        <p className="font-sans text-muted-foreground">
          Runs commands on the connected Redis or Valkey server, as redis-cli does. Commands that change data run at once, with no confirmation. Type clear to empty this log.
        </p>
        {log.map((l, i) => (
          <div key={i} className="mt-3">
            <div className="text-muted-foreground">&gt; {l.cmd}</div>
            <pre className={cn("break-all whitespace-pre-wrap", l.error && "text-destructive")}>{l.out}</pre>
          </div>
        ))}
        <div ref={end} />
      </div>
      <form
        className="flex items-center gap-2 border-t px-4 py-2"
        onSubmit={(e) => {
          e.preventDefault()
          run()
        }}
      >
        <span className="font-mono text-brand">&gt;</span>
        <Input
          aria-label="Command"
          className="font-mono"
          spellCheck={false}
          autoComplete="off"
          placeholder="GET key"
          value={line}
          onChange={(e) => setLine(e.target.value)}
          onKeyDown={(e) => {
            if (e.key !== "ArrowUp" && e.key !== "ArrowDown") return
            e.preventDefault()
            const at = Math.max(0, Math.min(history.items.length, history.at + (e.key === "ArrowUp" ? -1 : 1)))
            setHistory({ ...history, at })
            setLine(history.items[at] ?? "")
          }}
        />
        <Button size="sm" type="submit">
          Run
        </Button>
      </form>
    </div>
  )
}

mount(<Studio />)
