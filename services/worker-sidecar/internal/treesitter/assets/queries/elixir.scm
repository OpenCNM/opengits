;; Elixir AST Query
((call
  target: (identifier) @_def
  (arguments
    .
    [
      (call target: (identifier) @name)
      (binary_operator left: (call target: (identifier) @name))
      (identifier) @name
    ])) @definition.function
 (#match? @_def "^(def|defmacro)$"))

((call
  target: (identifier) @_defp
  (arguments
    .
    [
      (call target: (identifier) @name)
      (binary_operator left: (call target: (identifier) @name))
      (identifier) @name
    ])) @definition.function @definition.private
 (#match? @_defp "^(defp|defmacrop)$"))

((call
  target: (identifier) @_defmodule
  (arguments
    (alias) @name)) @definition.class
 (#match? @_defmodule "^(defmodule|defprotocol|defimpl)$"))

((call
  target: (identifier) @_imp
  (arguments
    (alias) @import.source)) @import
 (#match? @_imp "^(alias|import|use|require)$"))

((call
  target: (identifier) @_imp
  (arguments
    (alias) @import.source
    (keywords
      (pair
        key: (keyword) @_as
        value: (alias) @import.alias)))) @import
 (#match? @_imp "^(alias|import|use|require)$")
 (#match? @_as "^as\\b"))

((call
  target: (identifier) @_imp
  (arguments
    (dot
      left: (alias) @scoped_import.prefix
      right: (tuple (alias) @scoped_import.item)))) @scoped_import.block
 (#match? @_imp "^(alias|import|use|require)$"))

((call
  target: (identifier) @name
  (arguments)) @reference.call
 (#not-match? @name "^(def|defp|defmacro|defmacrop|defmodule|defprotocol|defimpl|defstruct|alias|import|use|require)$"))

(call
  target: (dot
    left: (_) @call.operand
    right: (identifier) @name)
  (arguments)) @reference.call
