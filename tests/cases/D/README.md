# Deterministic Cross-Component Cases

From the repository root, run all D cases with:

~~~bash
npm --prefix tests run test:d
~~~

The script discovers direct case directories, runs them in name order, and prints each result. Each case checks its own prerequisites and writes to its own Git-ignored `reports/<run>/` directory. The command returns nonzero if any case fails, encounters a setup error, or lacks a runner.

[Background upload](background-upload-restart/README.md) and [user profile](user-profile-restart/README.md) can be run individually without provider credentials. [Embedding configuration switch](embedding-config-switch/README.md) requires both embedding configurations and makes real API calls.

Add a D case using the [case directory standard](../../../spec/development/testing/case_directory.md), then update the [case index](../README.md).
