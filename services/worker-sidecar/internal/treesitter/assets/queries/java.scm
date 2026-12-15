;; Java AST Query
(method_declaration
  name: (identifier) @name) @definition.method

(constructor_declaration
  name: (identifier) @name) @definition.method

(class_declaration
  name: (identifier) @name) @definition.class

(interface_declaration
  name: (identifier) @name) @definition.interface

(enum_declaration
  name: (identifier) @name) @definition.type

(record_declaration
  name: (identifier) @name) @definition.class

(field_declaration
  (variable_declarator
    name: (identifier) @name)) @definition.variable

(constant_declaration
  (variable_declarator
    name: (identifier) @name)) @definition.variable

(method_invocation
  object: (_) @call.operand
  name: (identifier) @name) @reference.call

(method_invocation
  !object
  name: (identifier) @name) @reference.call

((import_declaration
  (scoped_identifier
    name: (identifier) @import.binding) @import.source) @import
 (#not-match? @import "\\*"))

((import_declaration
  (identifier) @import.source @import.binding) @import
 (#not-match? @import "\\*"))

(import_declaration
  (scoped_identifier) @import.source
  (asterisk) @import.dot) @import
