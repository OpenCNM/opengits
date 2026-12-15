;; Rust AST Query
(function_item
  name: (identifier) @name) @definition.function

(impl_item
  body: (declaration_list
    (function_item
      name: (identifier) @name) @definition.method))

(impl_item
  trait: (_)
  body: (declaration_list
    (function_item
      name: (identifier) @name) @definition.trait_method))

(struct_item
  name: (type_identifier) @name) @definition.class

(enum_item
  name: (type_identifier) @name) @definition.type

(trait_item
  name: (type_identifier) @name) @definition.interface

(type_item
  name: (type_identifier) @name) @definition.type

(const_item
  name: (identifier) @name) @definition.variable

(static_item
  name: (identifier) @name) @definition.variable

(macro_definition
  name: (identifier) @name) @definition.function

(call_expression
  function: (identifier) @name) @reference.call

(call_expression
  function: (field_expression
    value: (_) @call.operand
    field: (field_identifier) @name)) @reference.call

(call_expression
  function: (scoped_identifier
    path: (_) @call.operand
    name: (identifier) @name)) @reference.call

(call_expression
  function: (generic_function
    function: (identifier) @name)) @reference.call

(call_expression
  function: (generic_function
    function: (field_expression
      value: (_) @call.operand
      field: (field_identifier) @name))) @reference.call

(call_expression
  function: (generic_function
    function: (scoped_identifier
      path: (_) @call.operand
      name: (identifier) @name))) @reference.call

(mod_item
  name: (identifier) @mod.name
  !body)

(mod_item
  body: (declaration_list) @rust.mod_body) @rust.mod

(attribute_item) @rust.attr

(use_declaration
  argument: (identifier) @import.source @import.binding) @import

(use_declaration
  argument: (scoped_identifier
    name: (identifier) @import.binding) @import.source) @import

(use_declaration
  argument: (use_as_clause
    path: (identifier) @import.source @import.binding
    alias: (identifier) @import.alias)) @import

(use_declaration
  argument: (use_as_clause
    path: (scoped_identifier
      name: (identifier) @import.binding) @import.source
    alias: (identifier) @import.alias)) @import

(use_declaration
  argument: (use_wildcard
    (scoped_identifier) @import.source) @import.dot) @import

(use_declaration
  argument: (use_wildcard
    (identifier) @import.source) @import.dot) @import

(scoped_use_list
  path: (_) @rust_use.prefix
  list: (use_list) @rust_use.list)

(use_list
  (identifier) @rust_use.leaf)

(use_list
  (self) @rust_use.self)

(use_list
  (scoped_identifier
    name: (identifier) @rust_use.binding) @rust_use.scoped_leaf)

(use_list
  (use_as_clause
    path: (identifier) @rust_use.leaf
    alias: (identifier) @rust_use.alias))

(use_list
  (use_as_clause
    path: (scoped_identifier
      name: (identifier) @rust_use.binding) @rust_use.scoped_leaf
    alias: (identifier) @rust_use.alias))

(use_list
  (use_as_clause
    path: (self) @rust_use.self
    alias: (identifier) @rust_use.alias))

(use_list
  (use_wildcard
    (scoped_identifier) @rust_use.wildcard_path) @rust_use.wildcard)

(use_list
  (use_wildcard
    (identifier) @rust_use.wildcard_path) @rust_use.wildcard)

(use_list
  (use_wildcard) @rust_use.wildcard)

