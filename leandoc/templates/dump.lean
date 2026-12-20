/-
dump.lean writes one JSON object per declaration of
the modules listed in its argument file, one module
name per line, and one per module that has module
docstrings. leandoc runs it with the project's own
toolchain, through `lake env lean --run`, so the
records describe the build that is on disk.

It reads the elaborated environment, never source.
Proof terms need the private module data, so every
listed module is imported with `import all`.

With --project [Mathlib], print each module against a fixed
renderer (Init by default) and its own compiled imports. The
other requested modules are not part of that context.
-/
module
import all Lean.Environment
import all Lean.DocString.Extension
import Lean
open Lean Meta

/-- An auxiliary declaration is one Lean generated on
behalf of another, such as `foo._proof_1` or
`foo.match_1`. They get no record of their own; what
they mention is charged to whoever mentions them. -/
def isAux (n : Name) : Bool :=
  (privateToUserName n).isInternalDetail

/-- The constants `e` mentions, looking through
auxiliary declarations. -/
partial def refsOf (env : Environment) (self : Name) (e : Expr) : NameSet :=
  go e.getUsedConstants.toList {} {}
where
  go (todo : List Name) (seen out : NameSet) : NameSet :=
    match todo with
    | [] => out
    | c :: todo =>
      if seen.contains c || c == self then go todo seen out
      else if !isAux c then go todo (seen.insert c) (out.insert c)
      else match env.find? c with
        | none => go todo (seen.insert c) out
        | some ci =>
          let more := ci.type.getUsedConstants.toList ++
            ((ci.value? (allowOpaque := true)).map (·.getUsedConstants.toList)).getD []
          go (more ++ todo) (seen.insert c) out

def kindOf (env : Environment) (n : Name) : ConstantInfo → String
  | .thmInfo _ => "theorem"
  | .axiomInfo _ => "axiom"
  | .opaqueInfo _ => "opaque"
  | .quotInfo _ => "quot"
  | .ctorInfo _ => "constructor"
  | .recInfo _ => "recursor"
  | .inductInfo _ =>
    if isClass env n then "class"
    else if isStructure env n then "structure"
    else "inductive"
  | .defnInfo _ => if isInstanceCore env n then "instance" else "def"

def names (s : NameSet) : Json :=
  .arr (s.toArray.qsort Name.lt |>.map fun n => .str n.toString)

/-- Where `n` was written: the module and lines of its
own range, or of the nearest enclosing name that has
one. Generated declarations such as `Foo.mk.injEq` have
none of their own, and Lean makes some, such as
`Foo.eq_def`, in whichever module first needs them, so
the module that has the lines need not be the one that
has `n`. -/
partial def placeOf (n : Name) : MetaM (Option (Name × Nat × Nat)) := do
  let env ← getEnv
  match ← findDeclarationRanges? n, env.getModuleIdxFor? n with
  | some r, some idx =>
    return some (env.header.moduleNames[idx.toNat]!, r.range.pos.line, r.range.endPos.line)
  | _, _ => if n.isAtomic then return none else placeOf n.getPrefix

/-- Project records belong to the module that supplied the constant,
not to whichever sibling Lean chose for a shared name in this batch.
The renderer contains the dependencies' extensions, but only constants
from the project. In particular an unrelated module cannot install a
notation, delaborator or instance that changes a cached record. -/
structure Project where
  data : Environment
  owners : NameMap ModuleIdx
  classes : NameSet
  instances : NameSet

/-- Overlay compiled constants on the renderer. These private Lean
hooks are for documentation only, never elaboration. Visit the target
first and then its imports in declaration order. Install in reverse so
the owner's copy of a generated name wins, independent of batch order. -/
def projectEnv (base data : Environment) (idx : ModuleIdx) : Environment × Project := Id.run do
  let mut seen : NameSet := {}
  let mut todo := [idx]
  let mut deps := #[]
  while let i :: rest := todo do
    todo := rest
    let mod := data.header.moduleNames[i.toNat]!
    if seen.contains mod || (base.getModuleIdx? mod).isSome then continue
    seen := seen.insert mod
    deps := deps.push i
    for imp in data.header.moduleData[i.toNat]!.imports.reverse do
      if let some j := data.getModuleIdx? imp.module then todo := j :: todo
  let mut kernel := base.toKernelEnv
  let mut owners : NameMap ModuleIdx := {}
  for i in deps.reverse do
    for ci in data.header.moduleData[i.toNat]!.constants do
      kernel := kernel.add ci
      owners := owners.insert ci.name i
  let classes := (classExtension.getModuleEntries data idx).foldl
    (fun (set : NameSet) e => set.insert e.name) {}
  let mut instances : NameSet := {}
  for entry in instanceExtension.ext.getModuleEntries data idx do
    match entry with
    | .global e | .scoped _ e =>
      if let some n := e.globalName? then instances := instances.insert n
  return (base.setCheckedSync kernel, { data, owners, classes, instances })

def Project.entry [Inhabited α] (p : Project) (ext : MapDeclarationExtension α)
    (idx : ModuleIdx) (n : Name) : Option α :=
  let lookup := fun level =>
    ((ext.getModuleEntries p.data idx (level := level)).binSearch (n, default)
      (fun a b => Name.quickLt a.1 b.1)).map (·.2)
  lookup .exported <|> lookup .server

partial def Project.doc (p : Project) (env : Environment) (n : Name) : IO String := do
  let some idx := p.owners.find? n | return (← findSimpleDocString? env n).getD ""
  if let some target := p.entry inheritDocStringExt idx n then return ← p.doc env target
  if let some text := p.entry docStringExt idx n then return text
  if let some doc := p.entry versoDocStringExt idx n then
    return ← Doc.runMarkdown env (Doc.MarkdownM.run' (Doc.ToMarkdown.toMarkdown doc))
  return ""

partial def Project.place (p : Project) (n : Name) : MetaM (Option (Name × Nat × Nat)) := do
  let some idx := p.owners.find? n | return ← placeOf n
  if let some r := p.entry declRangeExt idx n then
    return some (p.data.header.moduleNames[idx.toNat]!, r.range.pos.line, r.range.endPos.line)
  if n.isAtomic then return none else p.place n.getPrefix

def record (mod : Name) (n : Name) (ci : ConstantInfo) (project : Option Project := none) : MetaM Json := do
  let env ← getEnv
  let sig ← try
      pure ((← PrettyPrinter.ppSignature n).fmt.pretty 100)
    catch _ => pure n.toString
  let (doc, place, kind) ← match project with
    | none => pure ((← findDocString? env n).getD "", ← placeOf n, kindOf env n ci)
    | some p => do
      let kind := if p.classes.contains n then "class" else if p.instances.contains n then "instance"
                  else kindOf p.data n ci
      pure (← p.doc env n, ← p.place n, kind)
  let (source, line, endLine) := place.getD (mod, 0, 0)
  let value := ci.value? (allowOpaque := true)
  return .mkObj [
    ("name", .str (privateToUserName n).toString),
    ("key", .str n.toString),
    ("kind", .str kind),
    ("module", .str mod.toString),
    ("source", .str source.toString),
    ("statement", .str sig),
    ("doc", .str doc),
    ("line", .num line),
    ("endLine", .num endLine),
    ("hasValue", .bool value.isSome),
    ("typeRefs", names (refsOf env n ci.type)),
    ("valueRefs", names ((value.map (refsOf env n)).getD {}))]

/-- The record of a module that has module docstrings:
all of them as its doc, and the lines of the first, which
is the header of the file. A source note cited there is
then found as a docstring is. -/
def moduleRecord (env : Environment) (mod : Name) : Option Json := do
  let docs ← getModuleDoc? env mod
  let first ← docs[0]?
  return .mkObj [
    ("name", .str mod.toString),
    ("key", .str mod.toString),
    ("kind", .str "module"),
    ("module", .str mod.toString),
    ("source", .str mod.toString),
    ("statement", .str s!"module {mod}"),
    ("doc", .str ("\n\n".intercalate (docs.map (·.doc.trimAscii.toString)).toList)),
    ("line", .num first.declarationRange.pos.line),
    ("endLine", .num first.declarationRange.endPos.line),
    ("hasValue", .bool false),
    ("typeRefs", .arr #[]),
    ("valueRefs", .arr #[])]

/-- Load the renderer once, then read the missing modules without
running their environment extensions. Keep the two environments alive
until every task that borrows their imported data has finished. -/
def projects (mods : Array Name) (renderer : Name) : IO Unit := do
  let imports : Array Import := #[{ module := renderer, importAll := true }]
  let (base, data) ← withImporting do
    let (_, state) ← (importModulesCore imports).run
    let base ← finalizeImport state imports {} (leakEnv := true) (loadExts := true)
    let wanted := mods.map fun m => { module := m, importAll := true : Import }
    let (_, state) ← (importModulesCore wanted).run state
    let data ← finalizeImport state (imports ++ wanted) {} (leakEnv := true) (loadExts := false)
    pure (base, data)
  let ctx : Core.Context := { fileName := "<leandoc>", fileMap := default, maxHeartbeats := 0 }
  let run (mod : Name) : IO (Array String) := do
    let some idx := data.getModuleIdx? mod | throw <| IO.userError s!"missing module {mod}"
    let (env, p) := projectEnv base data idx
    let act : MetaM (Array String) := do
      let mut rows := #[]
      for ci in data.header.moduleData[idx.toNat]!.constants do
        unless isAux ci.name do
          rows := rows.push (← record mod ci.name ci (some p)).compress
      if let some r := moduleRecord data mod then rows := rows.push r.compress
      return rows
    return (← act.run'.toIO ctx { env }).1
  let out ← IO.getStdout
  for i in [0:mods.size:32] do
    let tasks ← (mods.extract i (i+32)).mapM fun m => IO.asTask (run m)
    for task in tasks do
      for line in ← IO.ofExcept task.get do out.putStrLn line
  out.flush

public unsafe def main (args : List String) : IO UInt32 := do
  let listFile :: mode := args | IO.eprintln "usage: dump.lean <module-list-file>"; return 2
  let mods := (← IO.FS.lines listFile).filterMap fun l =>
    let l := l.trimAscii
    if l.isEmpty then none else some l.toName
  enableInitializersExecution
  initSearchPath (← findSysroot)
  if mode.head? == some "--project" then
    projects mods (mode.getD 1 "Init").toName
    return 0
  let env ← importModules (mods.map fun m => { module := m, importAll := true }) {}
    (loadExts := true) (level := .private)
  let wanted : NameSet := mods.foldl (·.insert ·) {}
  let out ← IO.getStdout
  let ctx : Core.Context := { fileName := "<leandoc>", fileMap := default, maxHeartbeats := 0 }
  -- Share the imported environment, but give each batch its own
  -- pretty-printer state. Drain in input order and bound the number
  -- of batches whose JSON can accumulate behind a slow declaration.
  let chunk (xs : Array (Name × Name × ConstantInfo)) : IO (Array String) := do
    let act := xs.mapM fun (mod, n, ci) => do
      return (← record mod n ci).compress
    return (← act.run'.toIO ctx { env }).1
  let mut tasks := #[]
  let mut batch := #[]
  for (n, ci) in env.constants.toList do
    if isAux n then continue
    let some idx := env.getModuleIdxFor? n | continue
    let mod := env.header.moduleNames[idx.toNat]!
    unless wanted.contains mod do continue
    batch := batch.push (mod, n, ci)
    if batch.size == 64 then
      tasks := tasks.push (← IO.asTask (chunk batch))
      batch := #[]
      if tasks.size == 32 then
        for task in tasks do
          for line in ← IO.ofExcept task.get do out.putStrLn line
        tasks := #[]
  tasks := tasks.push (← IO.asTask (chunk batch))
  for task in tasks do
    for line in ← IO.ofExcept task.get do out.putStrLn line
  for mod in mods do
    if let some r := moduleRecord env mod then out.putStrLn r.compress
  out.flush
  return 0
