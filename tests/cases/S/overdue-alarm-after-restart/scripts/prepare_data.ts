/** Prepare an ordinary Agent; all reminder knowledge comes from the test chat. */
import { request } from "../../product_api.ts";
import { AgentRoute } from "../../product_routes.ts";
export const AGENT_NAME = "Meeting companion";
export async function prepareData(base: string, llmId: number): Promise<void> {
  await request(base, "POST", AgentRoute.CREATE, {
    name: AGENT_NAME, description: "A conversational companion",
    character_settings: "Careful, honest and concise.", llm_config_id: llmId,
  });
}
