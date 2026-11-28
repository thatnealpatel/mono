module

public import Demo.Sealed

namespace Demo

/-- Uses a theorem from another module. -/
public theorem sealed_twice : sealed + sealed = 14 := by
  rw [sealed_eq]

end Demo
