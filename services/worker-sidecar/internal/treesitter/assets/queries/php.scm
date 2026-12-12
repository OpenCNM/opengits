;; PHP AST Query
(function_definition
  name: (name) @name) @definition.function

(method_declaration
  name: (name) @name) @definition.method

(class_declaration
  name: (name) @name) @definition.class

(interface_declaration
  name: (name) @name) @definition.interface

(trait_declaration
  name: (name) @name) @definition.class

(enum_declaration
  name: (name) @name) @definition.type

(function_call_expression
  function: [
    (name) @name
    (qualified_name (name) @name)
  ]) @reference.call

(member_call_expression
  object: (variable_name (name) @call.operand)
  name: (name) @name) @reference.call

((member_call_expression
  object: (_) @call.operand
  name: (name) @name) @reference.call
 (#not-match? @call.operand "^\\$"))

(nullsafe_member_call_expression
  object: (variable_name (name) @call.operand)
  name: (name) @name) @reference.call

((nullsafe_member_call_expression
  object: (_) @call.operand
  name: (name) @name) @reference.call
 (#not-match? @call.operand "^\\$"))

(scoped_call_expression
  scope: (_) @call.operand
  name: (name) @name) @reference.call

;; Imports: `use App\Models\Order;` and `use App\Services\{Auth, Mail as Mailer};`
(namespace_use_declaration
  (namespace_use_clause
    (qualified_name
      (name) @import.binding) @import.source
    (namespace_aliasing_clause
      (name) @import.alias)?)) @import

(namespace_use_declaration
  (namespace_use_clause
    (name) @import.source @import.binding
    (namespace_aliasing_clause
      (name) @import.alias)?)) @import

(namespace_use_declaration
  (namespace_name) @scoped_import.prefix
  (namespace_use_group
    (namespace_use_group_clause
      (namespace_name) @scoped_import.item
      (namespace_aliasing_clause
        (name) @scoped_import.alias)?))) @scoped_import.block
