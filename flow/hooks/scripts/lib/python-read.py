"""Recognize a small read-only verification script without executing its source."""

import ast
import os
import re


def read_node(node):
    if isinstance(node, ast.Import):
        return len(node.names) == 1 and node.names[0].name == "re"
    if isinstance(node, ast.ImportFrom):
        return (node.level == 0 and node.module == "pathlib"
                and len(node.names) == 1 and node.names[0].name == "Path")
    if isinstance(node, ast.alias):
        return node.asname is None
    if isinstance(node, ast.Name):
        return not node.id.startswith("__") and (
            isinstance(node.ctx, ast.Load) or node.id not in {"Path", "re", "print", "len"})
    if isinstance(node, ast.Attribute):
        return isinstance(node.ctx, ast.Load) and node.attr in {"read_text", "count", "findall"}
    if isinstance(node, ast.Call):
        fn = node.func
        if isinstance(fn, ast.Name):
            return fn.id in {"Path", "print", "len"}
        if isinstance(fn, ast.Attribute):
            return fn.attr in {"read_text", "count"} or (
                fn.attr == "findall" and isinstance(fn.value, ast.Name) and fn.value.id == "re")
        return False
    # No arbitrary attributes, keyword arguments (including print(file=)),
    # subscripts, callbacks, definitions, comprehensions or dynamic imports.
    return isinstance(node, (
        ast.Module, ast.Expr, ast.Assign, ast.Assert, ast.For, ast.Load, ast.Store,
        ast.List, ast.Tuple, ast.Constant, ast.BinOp, ast.Add, ast.Div, ast.Mult,
        ast.BoolOp, ast.And, ast.Or, ast.Compare, ast.Eq, ast.NotEq, ast.In,
        ast.NotIn, ast.Gt, ast.GtE, ast.Lt, ast.LtE,
    ))


def read_only(command):
    # Match Bash line boundaries literally. The FIRST matching delimiter
    # returns control to the shell, even in a Python multiline string.
    header, *lines = command.split("\n")
    match = re.fullmatch(r"""python3 - <<(['"])([A-Za-z_][A-Za-z_0-9]*)\1""", header)
    if not match or not lines or lines.pop() != match[2] or match[2] in lines:
        return False
    # Avoid a discrepancy with source-encoding detection on python3 stdin.
    if "\r" in command or any(re.search("coding[:=]", line) for line in lines[:2]):
        return False
    tree = ast.parse("\n".join(lines))
    return all(read_node(node) for node in ast.walk(tree))


if __name__ == "__main__":
    try:
        result = read_only(os.environb[b"BWT_CMD"].decode("ascii"))
    except (SyntaxError, ValueError, RecursionError):
        result = False
    print("read" if result else "unsupported")
