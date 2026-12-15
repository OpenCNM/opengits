;; Clojure AST Query
((list_lit
  .
  value: (sym_lit name: (sym_name) @_op)
  .
  value: (sym_lit name: (sym_name) @name)) @definition.function
 (#match? @_op "^(defn|defmacro|defmulti)$"))

((list_lit
  .
  value: (sym_lit name: (sym_name) @_op)
  .
  value: (sym_lit name: (sym_name) @name)) @definition.function @definition.private
 (#eq? @_op "defn-"))

((list_lit
  .
  value: (sym_lit name: (sym_name) @_op)
  .
  value: (sym_lit name: (sym_name) @name)) @definition.class
 (#match? @_op "^(defrecord|deftype|defprotocol|definterface)$"))

((list_lit
  .
  value: (sym_lit name: (sym_name) @_op)
  .
  value: (sym_lit name: (sym_name) @name)) @definition.variable
 (#match? @_op "^(def|defonce)$"))

((list_lit
  .
  value: (sym_lit name: (sym_name) @_op)
  .
  value: (sym_lit name: (sym_name) @package.name))
 (#eq? @_op "ns"))

((list_lit
  .
  value: (kwd_lit name: (kwd_name) @_req)
  value: (vec_lit
    .
    value: (sym_lit name: (sym_name) @import.source)) @import)
 (#match? @_req "^(require|require-macros)$"))

((list_lit
  .
  value: (kwd_lit name: (kwd_name) @_req)
  value: (vec_lit
    .
    value: (sym_lit name: (sym_name) @import.source)
    value: (kwd_lit name: (kwd_name) @_as)
    .
    value: (sym_lit name: (sym_name) @import.alias)) @import)
 (#match? @_req "^(require|require-macros)$")
 (#eq? @_as "as"))

((list_lit
  .
  value: (kwd_lit name: (kwd_name) @_req)
  value: (vec_lit
    .
    value: (sym_lit name: (sym_name) @import.source)
    value: (kwd_lit name: (kwd_name) @_refer)
    .
    value: (vec_lit
      value: (sym_lit name: (sym_name) @import.binding))) @import)
 (#match? @_req "^(require|require-macros)$")
 (#eq? @_refer "refer"))

((list_lit
  .
  value: (kwd_lit name: (kwd_name) @_req)
  value: (sym_lit name: (sym_name) @import.source) @import)
 (#match? @_req "^(require|require-macros)$"))

(list_lit
  .
  value: (sym_lit
    namespace: (sym_ns) @call.operand
    name: (sym_name) @name)) @reference.call

((list_lit
  .
  value: (sym_lit
    !namespace
    name: (sym_name) @name)) @reference.call
 (#not-match? @name "^(ns|def|defn|defn-|defonce|defmacro|defprotocol|defrecord|deftype|definterface|defmulti|defmethod|let|fn|if|do|loop|recur|quote|var|try|catch|finally|throw|cond|when|when-not|and|or|require|import|use)$"))
