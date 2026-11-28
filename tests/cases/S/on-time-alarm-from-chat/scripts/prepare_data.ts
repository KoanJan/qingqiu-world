/** Create an ordinary fresh Agent; the chat supplies its only reminder request. */
import { request } from "../../product_api.ts";
import { AgentRoute } from "../../product_routes.ts";
export const AGENT_NAME = "Reminder companion";
export async function prepareData(base: string, llmId: number): Promise<void> {
  await request(base, "POST", AgentRoute.CREATE, {
    name: AGENT_NAME, description: "A conversational companion",
    character_settings: "Careful, honest and concise.", llm_config_id: llmId,
  });
}
