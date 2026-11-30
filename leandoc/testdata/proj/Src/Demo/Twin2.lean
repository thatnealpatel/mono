import Demo.Basic

namespace Demo

/-- Twin.lean and Twin2.lean both have this name, so
no program can import the two. -/
def twin : Nat := second

theorem twin_eq : twin = first + 1 := second.eq_def

end Demo
