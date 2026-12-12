;; Dart AST Query
(function_signature
  name: (identifier) @name) @definition.function

(getter_signature
  name: (identifier) @name) @definition.method

(setter_signature
  name: (identifier) @name) @definition.method

(constructor_signature
  name: (identifier) @name) @definition.method

(factory_constructor_signature
  (identifier)
  (identifier) @name) @definition.method

(class_definition
  name: (identifier) @name) @definition.class

(enum_declaration
  name: (identifier) @name) @definition.type

(mixin_declaration
  name: (identifier) @name) @definition.class

(extension_declaration
  name: (identifier) @name) @definition.class

(_
  (identifier) @name
  .
  (selector (argument_part))) @reference.call

(_
  (identifier) @call.operand
  .
  (selector
    (unconditional_assignable_selector (identifier) @name))
  .
  (selector (argument_part))) @reference.call

(import_or_export
  (library_import
    (import_specification
      (configurable_uri
        (uri (string_literal) @import.source))
      (identifier)? @import.alias))) @import

((import_or_export
  (library_import
    (import_specification
      (configurable_uri
        (uri (string_literal) @import.source))
      (combinator (identifier) @import.binding) @_comb))) @import
 (#match? @_comb "^show\\b"))

(import_or_export
  (library_export
    (configurable_uri
      (uri (string_literal) @import.source)))) @import
