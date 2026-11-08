-- Neovim for Go without plugins: sandboxes have no network to install them, and the built-in LSP client is
-- enough to get gopls completion, navigation, diagnostics and formatting.

vim.g.mapleader = " "

vim.opt.number = true
vim.opt.relativenumber = true
vim.opt.signcolumn = "yes"
vim.opt.termguicolors = true
vim.opt.mouse = "a"
vim.opt.clipboard = "unnamedplus"
vim.opt.ignorecase = true
vim.opt.smartcase = true
vim.opt.splitright = true
vim.opt.splitbelow = true
vim.opt.updatetime = 250
vim.opt.completeopt = { "menuone", "noselect", "popup" }

-- Find files with :find, and search with :grep through ripgrep.
vim.opt.path:append("**")
vim.opt.wildignore:append({ "*/.git/*", "*/vendor/*" })
vim.opt.grepprg = "rg --vimgrep --smart-case"
vim.opt.grepformat = "%f:%l:%c:%m"

vim.keymap.set("n", "<leader>f", ":find ", { desc = "Find file" })
vim.keymap.set("n", "<leader>/", ":silent grep! ", { desc = "Search" })
vim.keymap.set("n", "<leader>q", vim.diagnostic.setqflist, { desc = "Diagnostics to quickfix" })
vim.keymap.set("n", "]q", "<cmd>cnext<cr>")
vim.keymap.set("n", "[q", "<cmd>cprev<cr>")

vim.diagnostic.config({ virtual_text = true, severity_sort = true, float = { border = "rounded" } })

-- Start gopls for Go files, rooted at the nearest go.work or go.mod.
vim.api.nvim_create_autocmd("FileType", {
  pattern = { "go", "gomod", "gowork", "gotmpl" },
  callback = function(args)
    vim.lsp.start({
      name = "gopls",
      cmd = { "gopls" },
      root_dir = vim.fs.root(args.buf, { "go.work", "go.mod", ".git" }),
      settings = {
        gopls = {
          gofumpt = false,
          staticcheck = true,
          usePlaceholders = true,
          analyses = { unusedparams = true, shadow = true },
          hints = { parameterNames = true, assignVariableTypes = true },
        },
      },
    })
  end,
})

-- Organize imports and format Go files on save, like goimports.
vim.api.nvim_create_autocmd("BufWritePre", {
  pattern = "*.go",
  callback = function(args)
    local client = vim.lsp.get_clients({ bufnr = args.buf, name = "gopls" })[1]
    if not client then
      return
    end

    local params = vim.lsp.util.make_range_params(0, client.offset_encoding)
    params.context = { only = { "source.organizeImports" }, diagnostics = {} }

    local result = client.request_sync("textDocument/codeAction", params, 1000, args.buf)
    for _, action in pairs(result and result.result or {}) do
      if action.edit then
        vim.lsp.util.apply_workspace_edit(action.edit, client.offset_encoding)
      end
    end

    vim.lsp.buf.format({ bufnr = args.buf, timeout_ms = 1000 })
  end,
})

-- Keys for buffers with a language server. K (hover) and [d / ]d (diagnostics) are Neovim defaults.
vim.api.nvim_create_autocmd("LspAttach", {
  callback = function(args)
    local map = function(lhs, rhs, desc)
      vim.keymap.set("n", lhs, rhs, { buffer = args.buf, desc = desc })
    end

    map("gd", vim.lsp.buf.definition, "Go to definition")
    map("gr", vim.lsp.buf.references, "References")
    map("gi", vim.lsp.buf.implementation, "Implementations")
    map("gy", vim.lsp.buf.type_definition, "Type definition")
    map("<leader>rn", vim.lsp.buf.rename, "Rename")
    map("<leader>ca", vim.lsp.buf.code_action, "Code action")
    map("<leader>e", vim.diagnostic.open_float, "Show diagnostic")
    map("<leader>ih", function()
      vim.lsp.inlay_hint.enable(not vim.lsp.inlay_hint.is_enabled({ bufnr = args.buf }), { bufnr = args.buf })
    end, "Toggle inlay hints")

    -- Completion from gopls with <C-Space> (or <C-x><C-o>).
    vim.keymap.set("i", "<C-Space>", "<C-x><C-o>", { buffer = args.buf, desc = "Complete" })
  end,
})

-- Run tests and the linter into the quickfix list.
vim.api.nvim_create_user_command("GoTest", function()
  vim.cmd.compiler("go")
  vim.opt_local.makeprg = "go test ./..."
  vim.cmd("make")
end, { desc = "go test ./..." })

vim.api.nvim_create_user_command("GoLint", function()
  vim.opt_local.makeprg = "golangci-lint run --output.text.path=stdout --output.text.print-issued-lines=false ./..."
  vim.opt_local.errorformat = "%f:%l:%c: %m"
  vim.cmd("make")
end, { desc = "golangci-lint run ./..." })
