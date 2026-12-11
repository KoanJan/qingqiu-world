# KB tokenizer vocabulary

The server embeds the original `cl100k_base.tiktoken` vocabulary used by OpenAI's tiktoken. The upstream encoding definition publishes the source URL and expected SHA-256, which the Go regression test verifies. [Upstream encoding definition](https://github.com/openai/tiktoken/blob/main/tiktoken_ext/openai_public.py#L68-L72)

The vocabulary is distributed under the [upstream MIT license](LICENSE.tiktoken). [License confirmation](https://github.com/openai/tiktoken/issues/92)
