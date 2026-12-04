import { readFileSync } from 'node:fs';

export default function (cmd) {
  const job = JSON.parse(readFileSync('cpa-tool.json', 'utf8'));
  const toolNames = [];
  for (const tool of job.Tools || []) {
    const name = 'cpa_' + tool.Name;
    toolNames.push(name);
    cmd.addTool({
      schema: {
        name,
        description: tool.Description || '',
        input_schema: tool.Parameters,
      },
      run: async () => ({ ok: false, error: 'This function is handled by the API client.' }),
    });
  }
  cmd.setActiveTools(toolNames);
  cmd.hooks({
    transformSystemPrompt: () => job.Instructions || 'Answer the conversation using the supplied history.',
    transformContext: () => job.History,
  });
  process.stdout.write(JSON.stringify({ type: 'cpa_tool_bridge_loaded' }) + '\n');
}
