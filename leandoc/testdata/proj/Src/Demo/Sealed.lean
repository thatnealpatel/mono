module

namespace Demo

public def sealed : Nat := 7

private theorem sealed_aux : sealed = 7 := rfl

public theorem sealed_eq : sealed = 7 := sealed_aux

end Demo
