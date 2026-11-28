namespace Demo

/-- The first definition. -/
def first : Nat := 1

section
variable (n : Nat)

theorem first_pos : 0 < first := Nat.one_pos
end

def second : Nat := first + 1

def exampleFlag := false
#check exampleFlag

@[simp] theorem second_eq : second = 2 := rfl

instance : Inhabited (Fin 3) := ⟨0⟩

/-- Addition with zero on the left, by cases. -/
theorem zero_add' : ∀ n : Nat, 0 + n = n
  | 0 => rfl
  | n + 1 => congrArg Nat.succ (zero_add' n)

private theorem helper (n : Nat) : n + 0 = n := rfl

theorem uses_helper (n : Nat) : n + 0 = n :=
  helper n

axiom postulate : first = 1

end Demo
