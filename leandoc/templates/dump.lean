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
-/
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

def record (mod : Name) (n : Name) (ci : ConstantInfo) : MetaM Json := do
  let env ← getEnv
  let sig ← try
      pure ((← PrettyPrinter.ppSignature n).fmt.pretty 100)
    catch _ => pure n.toString
  let doc := (← findDocString? env n).getD ""
  let (source, line, endLine) := (← placeOf n).getD (mod, 0, 0)
  let value := ci.value? (allowOpaque := true)
  return .mkObj [
    ("name", .str (privateToUserName n).toString),
    ("key", .str n.toString),
    ("kind", .str (kindOf env n ci)),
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

unsafe def main (args : List String) : IO UInt32 := do
  let [listFile] := args | IO.eprintln "usage: dump.lean <module-list-file>"; return 2
  let mods := (← IO.FS.lines listFile).filterMap fun l =>
    let l := l.trimAscii
    if l.isEmpty then none else some l.toName
  enableInitializersExecution
  initSearchPath (← findSysroot)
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
